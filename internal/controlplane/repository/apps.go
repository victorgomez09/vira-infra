package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

type AppStore struct {
	db     *sql.DB
	notify func()
}

func NewAppStore(db *sql.DB, notify func()) *AppStore {
	return &AppStore{db: db, notify: notify}
}

func (s *AppStore) Apps(ctx context.Context, id string) ([]models.App, error) {
	return ReadApps(ctx, s.db, id)
}

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadApps(ctx context.Context, db Reader, id string) ([]models.App, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.app_id, a.config, a.config_version, a.runtime_version,
			(SELECT json_group_array(json_object('placement_id', p.placement_id, 'node_id', p.node_id) ORDER BY p.placement_id)
				FROM (SELECT placement_id,node_id FROM placements WHERE managed_app_id=a.app_id
					UNION ALL SELECT placement_id,node_id FROM pending_app_replicas WHERE app_id=a.app_id) p),
			(SELECT json_group_array(json_object('filename', s.filename, 'mount_path', s.mount_path) ORDER BY s.filename)
				FROM app_secrets s WHERE s.app_id=a.app_id),
			(SELECT json_object('min_replicas', s.min_replicas, 'max_replicas', s.max_replicas,
				'target_cpu_percent', s.target_cpu_percent, 'target_memory_percent', s.target_memory_percent,
				'enabled', json(CASE WHEN s.hpa_enabled=1 THEN 'true' ELSE 'false' END),
				'fixed_replicas', s.fixed_replicas, 'desired_replicas', s.desired_replicas)
				FROM app_scheduling s WHERE s.app_id=a.app_id),
			EXISTS (SELECT 1 FROM route_deletions d WHERE d.app_id=a.app_id)
		FROM apps a WHERE ?='' OR a.app_id=? ORDER BY a.slug`, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	apps := []models.App{}
	for rows.Next() {
		var app models.App
		var config, replicas, secrets, scaling []byte
		if err := rows.Scan(&app.ID, &config, &app.ConfigVersion, &app.RuntimeVersion, &replicas, &secrets, &scaling, &app.Deleting); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(config, &app.AppConfig); err != nil {
			return nil, fmt.Errorf("decode app %q config: %w", app.ID, err)
		}
		if err := json.Unmarshal(replicas, &app.Replicas); err != nil {
			return nil, fmt.Errorf("decode app %q replicas: %w", app.ID, err)
		}
		if err := json.Unmarshal(secrets, &app.Secrets); err != nil {
			return nil, fmt.Errorf("decode app %q secret metadata: %w", app.ID, err)
		}
		if scaling != nil {
			var settings struct {
				models.Autoscaling
				FixedReplicas int `json:"fixed_replicas"`
			}
			if err := json.Unmarshal(scaling, &settings); err != nil {
				return nil, fmt.Errorf("decode app %q autoscaling: %w", app.ID, err)
			}
			app.Autoscaling, app.ReplicaCount = &settings.Autoscaling, settings.FixedReplicas
		}
		apps = append(apps, app)
	}
	return apps, rows.Err()
}

func (s *AppStore) SaveApp(ctx context.Context, change models.AppMutation) (models.App, error) {
	app := change.App
	config, err := json.Marshal(app.AppConfig)
	if err != nil {
		return models.App{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return models.App{}, err
	}
	defer tx.Rollback()

	if app.InternalName != "" {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id<>? AND json_extract(config, '$.internal_name')=?)`, app.ID, app.InternalName).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if exists {
			return models.App{}, models.ErrInternalNameTaken
		}
	}

	if app.PublicPort != 0 {
		protocol := app.TransportProtocol
		if protocol == "" {
			protocol = "tcp"
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id<>?
			AND json_extract(config,'$.public_port')=?
			AND COALESCE(NULLIF(json_extract(config,'$.transport_protocol'),''),'tcp')=?)`, app.ID, app.PublicPort, protocol).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if exists {
			return models.App{}, models.ErrPublicPortTaken
		}
	}
	if app.Routed() {
		var exists bool
		if app.Domain != "" {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id<>? AND json_extract(config, '$.domain')=?)`, app.ID, app.Domain).Scan(&exists); err != nil {
				return models.App{}, err
			}
			if exists {
				return models.App{}, models.ErrDomainTaken
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM placements p JOIN nodes n ON n.node_id=p.node_id
			WHERE p.managed_app_id=? AND (n.route_coordination=0 OR n.self_fencing=0))`, app.ID).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if exists {
			return models.App{}, models.ErrRouteNode
		}
	}
	if app.RequiresL4() {
		var unsupported bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM placements p JOIN nodes n ON n.node_id=p.node_id
			WHERE p.managed_app_id=? AND n.l4_services=0)`, app.ID).Scan(&unsupported); err != nil {
			return models.App{}, err
		}
		if unsupported {
			return models.App{}, models.ErrL4Node
		}
	}
	domainOnly := false
	if !change.Create {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id=?)`, app.ID).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if !exists {
			return models.App{}, models.ErrAppNotFound
		}
		var oldConfig []byte
		var deleting bool
		if err := tx.QueryRowContext(ctx, `SELECT config,
			EXISTS(SELECT 1 FROM route_deletions WHERE app_id=apps.app_id) FROM apps WHERE app_id=?`, app.ID).Scan(&oldConfig, &deleting); err != nil {
			return models.App{}, err
		}
		var old models.AppConfig
		if err := json.Unmarshal(oldConfig, &old); err != nil {
			return models.App{}, fmt.Errorf("decode existing app config: %w", err)
		}
		if deleting {
			return models.App{}, models.ErrAppDeleting
		}
		if (old.Domain != "" && app.Domain == "") || (old.PublicPort != 0 && old.PublicPort != app.PublicPort) {
			return models.App{}, models.ErrRouteChange
		}
		oldProtocol, newProtocol := old.TransportProtocol, app.TransportProtocol
		if oldProtocol == "" {
			oldProtocol = "tcp"
		}
		if newProtocol == "" {
			newProtocol = "tcp"
		}
		if oldProtocol != newProtocol || old.HealthPort != app.HealthPort {
			return models.App{}, models.ErrTransportChange
		}
		var automatic bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_scheduling WHERE app_id=?)`, app.ID).Scan(&automatic); err != nil {
			return models.App{}, err
		}
		if automatic != (app.Autoscaling != nil) {
			return models.App{}, models.ErrSchedulingMode
		}
		if old.Domain != "" && app.Domain != "" && old.Domain != app.Domain &&
			change.Secrets == nil && (change.SecretChanges == nil ||
				len(change.SecretChanges.Upsert) == 0 && len(change.SecretChanges.Delete) == 0) && change.DeploymentID == "" {
			old.Domain = app.Domain
			comparableConfig, err := json.Marshal(old)
			if err != nil {
				return models.App{}, err
			}
			if bytes.Equal(comparableConfig, config) {
				current, err := ReadApps(ctx, tx, app.ID)
				if err != nil {
					return models.App{}, err
				}
				if len(current) != 1 {
					return models.App{}, models.ErrAppNotFound
				}
				domainOnly = sameScheduling(current[0], app)
			}
		}
	}

	if change.Create {
		_, err = tx.ExecContext(ctx, `INSERT INTO apps (app_id, slug, config, config_version) VALUES (?, ?, ?, 1)`,
			app.ID, app.Slug, config)
	} else {
		if change.ExpectedVersion != nil {
			err = tx.QueryRowContext(ctx, `
			UPDATE apps SET slug=?, config=?, runtime_version=CASE WHEN ? THEN runtime_version ELSE config_version+1 END, config_version=config_version+1
			WHERE app_id=? AND config_version=? RETURNING config_version`,
				app.Slug, config, domainOnly, app.ID, *change.ExpectedVersion).Scan(&app.ConfigVersion)
			if errors.Is(err, sql.ErrNoRows) {
				return models.App{}, models.ErrAppVersionConflict
			}
		} else {
			err = tx.QueryRowContext(ctx, `
			UPDATE apps SET slug=?, config=?, runtime_version=CASE WHEN ? THEN runtime_version ELSE config_version+1 END, config_version=config_version+1 WHERE app_id=? RETURNING config_version`,
				app.Slug, config, domainOnly, app.ID).Scan(&app.ConfigVersion)
		}
	}
	if err != nil {
		var dbErr *sqlite.Error
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return models.App{}, models.ErrAppNotFound
		case errors.As(err, &dbErr) && dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE:
			return models.App{}, models.ErrSlugTaken
		default:
			return models.App{}, err
		}
	}
	if domainOnly {
		apps, err := ReadApps(ctx, tx, app.ID)
		if err != nil {
			return models.App{}, err
		}
		if len(apps) != 1 {
			return models.App{}, fmt.Errorf("app %q missing after write", app.ID)
		}
		return apps[0], commitAndNotify(tx, s.notify)
	}
	if change.Secrets != nil {
		if err := ReplaceSecrets(ctx, tx, app.ID, *change.Secrets); err != nil {
			return models.App{}, err
		}
	}
	if change.SecretChanges != nil {
		if err := PatchSecrets(ctx, tx, app.ID, *change.SecretChanges); err != nil {
			return models.App{}, err
		}
	}
	if app.Autoscaling != nil {
		if err := saveScheduledApp(ctx, tx, app, config, change.Create); err != nil {
			return models.App{}, err
		}
		if !change.Create {
			if _, err := tx.ExecContext(ctx, `UPDATE nodes SET revision=revision+1 WHERE node_id IN
				(SELECT node_id FROM placements WHERE managed_app_id=?)`, app.ID); err != nil {
				return models.App{}, err
			}
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pending_app_replicas WHERE app_id=?`, app.ID); err != nil {
			return models.App{}, err
		}
		var err error
		if app.Image == "" {
			err = savePendingAppReplicas(ctx, tx, change)
		} else {
			err = updateAppReplicas(ctx, tx, change)
		}
		if err != nil {
			return models.App{}, err
		}
	}
	if change.DeploymentID != "" {
		if change.ExpectedVersion == nil || change.Create {
			return models.App{}, models.ErrAppVersionConflict
		}
		result, err := tx.ExecContext(ctx, `UPDATE builds SET status='succeeded'
			WHERE build_id=? AND status='published' AND app_id=? AND expected_version=?`,
			change.DeploymentID, app.ID, *change.ExpectedVersion)
		if err != nil {
			return models.App{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return models.App{}, err
		}
		if count != 1 {
			return models.App{}, models.ErrAppVersionConflict
		}
	}
	apps, err := ReadApps(ctx, tx, app.ID)
	if err != nil {
		return models.App{}, err
	}
	if len(apps) != 1 {
		return models.App{}, fmt.Errorf("app %q missing after write", app.ID)
	}
	return apps[0], commitAndNotify(tx, s.notify)
}

func sameScheduling(current, next models.App) bool {
	if current.Autoscaling == nil || next.Autoscaling == nil {
		if current.Autoscaling != nil || next.Autoscaling != nil || len(current.Replicas) != len(next.Replicas) {
			return false
		}
		replicas := make(map[models.Placement]bool, len(current.Replicas))
		for _, replica := range current.Replicas {
			replicas[replica] = true
		}
		for _, replica := range next.Replicas {
			if !replicas[replica] {
				return false
			}
		}
		return true
	}
	a, b := *current.Autoscaling, *next.Autoscaling
	a.DesiredReplicas, b.DesiredReplicas = 0, 0
	aEnabled, bEnabled := a.IsEnabled(), b.IsEnabled()
	a.Enabled, b.Enabled = &aEnabled, &bEnabled
	return reflect.DeepEqual(a, b) && (aEnabled || current.ReplicaCount == next.ReplicaCount)
}

func saveScheduledApp(ctx context.Context, tx *sql.Tx, app models.App, config []byte, create bool) error {
	policy := app.Autoscaling
	desired := app.ReplicaCount
	if policy.IsEnabled() {
		desired = policy.MinReplicas
	}
	if create {
		app.ConfigVersion = 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_scheduling
			(app_id,min_replicas,max_replicas,target_cpu_percent,desired_replicas,hpa_enabled,target_memory_percent,fixed_replicas)
			VALUES (?,?,?,?,?,?,?,?)`, app.ID, policy.MinReplicas, policy.MaxReplicas, policy.TargetCPUPercent, desired,
			policy.IsEnabled(), policy.TargetMemoryPercent, app.ReplicaCount); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE app_scheduling SET min_replicas=?, max_replicas=?,
			target_cpu_percent=?, target_memory_percent=?, hpa_enabled=?, fixed_replicas=?,
			desired_replicas=CASE WHEN ? THEN MIN(MAX(desired_replicas, ?), ?) ELSE ? END WHERE app_id=?`,
			policy.MinReplicas, policy.MaxReplicas, policy.TargetCPUPercent, policy.TargetMemoryPercent,
			policy.IsEnabled(), app.ReplicaCount, policy.IsEnabled(), policy.MinReplicas, policy.MaxReplicas, app.ReplicaCount, app.ID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO app_revisions (app_id,version,config) VALUES (?,?,?)`,
		app.ID, app.ConfigVersion, config); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO app_revision_secrets (app_id,version,filename,mount_path,ciphertext)
		SELECT app_id, ?, filename, mount_path, ciphertext FROM app_secrets WHERE app_id=?`, app.ConfigVersion, app.ID)
	if err != nil {
		return err
	}
	if len(app.MigrationCommand) != 0 && app.Image == "" {
		return validateMigrationSecretMounts(ctx, tx, app.ID, app.ConfigVersion, app.Volumes)
	}
	if len(app.MigrationCommand) != 0 {
		return enqueueMigrationTx(ctx, tx, uuid.New().String(), app.ID, app.ConfigVersion, app.MigrationCommand, time.Now())
	}
	return nil
}

func validateReplicaNode(ctx context.Context, tx *sql.Tx, app models.App, nodeID string, hasSecrets, hasNodeToken, checkPull bool) error {
	var routeOK, fencingOK, l4OK, imagePullOK bool
	err := tx.QueryRowContext(ctx, `SELECT route_coordination, self_fencing, l4_services, image_pull FROM nodes WHERE node_id=?`, nodeID).
		Scan(&routeOK, &fencingOK, &l4OK, &imagePullOK)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", models.ErrReplicaNode, nodeID)
	}
	if err != nil {
		return err
	}
	if app.Routed() && (!routeOK || !fencingOK) {
		return models.ErrRouteNode
	}
	if app.RequiresL4() && !l4OK {
		return models.ErrL4Node
	}
	if checkPull && app.PullImage && !imagePullOK {
		return fmt.Errorf("%w: node %s does not support image refresh", models.ErrInvalidApp, nodeID)
	}
	if hasSecrets && !hasNodeToken {
		return fmt.Errorf("%w: %s", models.ErrSecretNode, nodeID)
	}
	return nil
}

func savePendingAppReplicas(ctx context.Context, tx *sql.Tx, change models.AppMutation) error {
	app := change.App
	var hasSecrets bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_secrets WHERE app_id=?)`, app.ID).Scan(&hasSecrets); err != nil {
		return err
	}
	for _, replica := range app.Replicas {
		if err := validateReplicaNode(ctx, tx, app, replica.NodeID, hasSecrets, change.HasNodeToken[replica.NodeID], false); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM placements WHERE placement_id=?
			UNION ALL SELECT 1 FROM pending_app_replicas WHERE placement_id=?)`, replica.ID, replica.ID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return models.ErrPlacementTaken
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO pending_app_replicas (placement_id,app_id,node_id) VALUES (?,?,?)`,
			replica.ID, app.ID, replica.NodeID); err != nil {
			return err
		}
	}
	return nil
}

func updateAppReplicas(ctx context.Context, tx *sql.Tx, change models.AppMutation) error {
	app := change.App
	var hasSecrets bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_secrets WHERE app_id=?)`, app.ID).Scan(&hasSecrets); err != nil {
		return err
	}
	nodes := make(map[string]bool)
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT node_id FROM placements WHERE managed_app_id=?`, app.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var nodeID string
		if err := rows.Scan(&nodeID); err != nil {
			rows.Close()
			return err
		}
		nodes[nodeID] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	keep := make([]string, 0, len(app.Replicas))
	for _, replica := range app.Replicas {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_app_replicas WHERE placement_id=?)`, replica.ID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return models.ErrPlacementTaken
		}
		if err := validateReplicaNode(ctx, tx, app, replica.NodeID, hasSecrets, change.HasNodeToken[replica.NodeID], true); err != nil {
			return err
		}
		if app.Routed() {
			var otherNode bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM placements WHERE placement_id=? AND managed_app_id=? AND node_id<>?)`,
				replica.ID, app.ID, replica.NodeID).Scan(&otherNode); err != nil {
				return err
			}
			if otherNode {
				return fmt.Errorf("%w: cannot move routed placement %s directly", models.ErrInvalidApp, replica.ID)
			}
		}
		var id string
		err := tx.QueryRowContext(ctx, `
			INSERT INTO placements (placement_id, node_id, app_id, managed_app_id) VALUES (?, ?, ?, ?)
			ON CONFLICT(placement_id) DO UPDATE SET node_id=excluded.node_id, route_draining=0,
				status=CASE WHEN placements.node_id=excluded.node_id THEN placements.status END
				WHERE placements.managed_app_id=excluded.managed_app_id
			RETURNING placement_id`, replica.ID, replica.NodeID, app.ID, app.ID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", models.ErrPlacementTaken, replica.ID)
		}
		if err != nil {
			return err
		}
		keep = append(keep, id)
		if _, err := tx.ExecContext(ctx, `DELETE FROM route_drains WHERE placement_id=?`, id); err != nil {
			return err
		}
		nodes[replica.NodeID] = true
	}
	ids, err := json.Marshal(keep)
	if err != nil {
		return err
	}
	query := `DELETE FROM placements WHERE managed_app_id=? AND placement_id NOT IN (SELECT value FROM json_each(?))`
	if app.Routed() {
		query = `UPDATE placements SET route_draining=1 WHERE managed_app_id=? AND placement_id NOT IN (SELECT value FROM json_each(?))`
	}
	if _, err := tx.ExecContext(ctx, query, app.ID, string(ids)); err != nil {
		return err
	}
	for nodeID := range nodes {
		if _, err := tx.ExecContext(ctx, `UPDATE nodes SET revision=revision+1 WHERE node_id=?`, nodeID); err != nil {
			return err
		}
	}
	return nil
}

func (s *AppStore) DeleteApp(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var config []byte
	if err := tx.QueryRowContext(ctx, `SELECT config FROM apps WHERE app_id=?`, id).Scan(&config); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, models.ErrAppNotFound
		}
		return false, err
	}
	var migrationActive bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs WHERE kind='migration' AND app_id=?
		AND status IN ('queued','assigned','running','uncertain'))`, id).Scan(&migrationActive); err != nil {
		return false, err
	}
	if migrationActive {
		return false, models.ErrAppMigrationActive
	}
	var app models.AppConfig
	if err := json.Unmarshal(config, &app); err != nil {
		return false, fmt.Errorf("decode app config: %w", err)
	}
	if app.Routed() {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO route_deletions(app_id) VALUES(?)`, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE placements SET route_draining=1 WHERE managed_app_id=?`, id); err != nil {
			return false, err
		}
		return true, commitAndNotify(tx, s.notify)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nodes SET revision=revision+1
		WHERE node_id IN (SELECT node_id FROM placements WHERE managed_app_id=?)`, id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM apps WHERE app_id=?`, id)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else if n == 0 {
		return false, models.ErrAppNotFound
	}
	return false, commitAndNotify(tx, s.notify)
}
