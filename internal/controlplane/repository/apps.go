package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

type AppStore struct {
	db *sql.DB
}

func NewAppStore(db *sql.DB) *AppStore {
	return &AppStore{db: db}
}

func (s *AppStore) Apps(ctx context.Context, id string) ([]models.App, error) {
	return ReadApps(ctx, s.db, id)
}

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadApps(ctx context.Context, db Reader, id string) ([]models.App, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.app_id, a.config, a.config_version,
			(SELECT json_group_array(json_object('placement_id', p.placement_id, 'node_id', p.node_id) ORDER BY p.placement_id)
				FROM placements p WHERE p.managed_app_id=a.app_id),
			(SELECT json_group_array(json_object('filename', s.filename, 'mount_path', s.mount_path) ORDER BY s.filename)
				FROM app_secrets s WHERE s.app_id=a.app_id),
			(SELECT json_object('min_replicas', s.min_replicas, 'max_replicas', s.max_replicas,
				'target_cpu_percent', s.target_cpu_percent, 'desired_replicas', s.desired_replicas)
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
		if err := rows.Scan(&app.ID, &config, &app.ConfigVersion, &replicas, &secrets, &scaling, &app.Deleting); err != nil {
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
			app.Autoscaling = &models.Autoscaling{}
			if err := json.Unmarshal(scaling, app.Autoscaling); err != nil {
				return nil, fmt.Errorf("decode app %q autoscaling: %w", app.ID, err)
			}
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

	if app.Domain != "" {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id<>? AND json_extract(config, '$.domain')=?)`, app.ID, app.Domain).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if exists {
			return models.App{}, models.ErrDomainTaken
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM placements p JOIN nodes n ON n.node_id=p.node_id
			WHERE p.managed_app_id=? AND (n.route_coordination=0 OR n.self_fencing=0))`, app.ID).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if exists {
			return models.App{}, models.ErrRouteNode
		}
		for _, replica := range app.Replicas {
			var supported bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE node_id=? AND route_coordination=1 AND self_fencing=1)`, replica.NodeID).Scan(&supported); err != nil {
				return models.App{}, err
			}
			if !supported {
				return models.App{}, models.ErrRouteNode
			}
		}
	}
	if !change.Create {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM apps WHERE app_id=?)`, app.ID).Scan(&exists); err != nil {
			return models.App{}, err
		}
		if !exists {
			return models.App{}, models.ErrAppNotFound
		}
		var oldDomain sql.NullString
		var deleting bool
		if err := tx.QueryRowContext(ctx, `SELECT json_extract(config, '$.domain'),
			EXISTS(SELECT 1 FROM route_deletions WHERE app_id=apps.app_id) FROM apps WHERE app_id=?`, app.ID).Scan(&oldDomain, &deleting); err != nil {
			return models.App{}, err
		}
		if deleting {
			return models.App{}, models.ErrAppDeleting
		}
		if oldDomain.Valid && oldDomain.String != "" && oldDomain.String != app.Domain {
			return models.App{}, models.ErrRouteChange
		}
		var automatic bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_scheduling WHERE app_id=?)`, app.ID).Scan(&automatic); err != nil {
			return models.App{}, err
		}
		if automatic != (app.Autoscaling != nil) {
			return models.App{}, models.ErrSchedulingMode
		}
	}

	if change.Create {
		_, err = tx.ExecContext(ctx, `INSERT INTO apps (app_id, slug, config, config_version) VALUES (?, ?, ?, 1)`,
			app.ID, app.Slug, config)
	} else {
		err = tx.QueryRowContext(ctx, `
			UPDATE apps SET slug=?, config=?, config_version=config_version+1 WHERE app_id=? RETURNING config_version`,
			app.Slug, config, app.ID).Scan(&app.ConfigVersion)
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
		if err := updateAppReplicas(ctx, tx, change); err != nil {
			return models.App{}, err
		}
	}
	apps, err := ReadApps(ctx, tx, app.ID)
	if err != nil {
		return models.App{}, err
	}
	if len(apps) != 1 {
		return models.App{}, fmt.Errorf("app %q missing after write", app.ID)
	}
	return apps[0], tx.Commit()
}

func saveScheduledApp(ctx context.Context, tx *sql.Tx, app models.App, config []byte, create bool) error {
	policy := app.Autoscaling
	if create {
		app.ConfigVersion = 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_scheduling
			(app_id,min_replicas,max_replicas,target_cpu_percent,desired_replicas)
			VALUES (?,?,?,?,?)`, app.ID, policy.MinReplicas, policy.MaxReplicas, policy.TargetCPUPercent, policy.MinReplicas); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE app_scheduling SET min_replicas=?, max_replicas=?,
			target_cpu_percent=?, desired_replicas=MIN(MAX(desired_replicas, ?), ?) WHERE app_id=?`,
			policy.MinReplicas, policy.MaxReplicas, policy.TargetCPUPercent, policy.MinReplicas, policy.MaxReplicas, app.ID); err != nil {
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
	return err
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
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM nodes WHERE node_id=?)`, replica.NodeID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: %s", models.ErrReplicaNode, replica.NodeID)
		}
		if hasSecrets && !change.HasNodeToken[replica.NodeID] {
			return fmt.Errorf("%w: %s", models.ErrSecretNode, replica.NodeID)
		}
		if app.Domain != "" {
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
	if app.Domain != "" {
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
	var domain sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT json_extract(config,'$.domain') FROM apps WHERE app_id=?`, id).Scan(&domain); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, models.ErrAppNotFound
		}
		return false, err
	}
	if domain.Valid && domain.String != "" {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO route_deletions(app_id) VALUES(?)`, id); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE placements SET route_draining=1 WHERE managed_app_id=?`, id); err != nil {
			return false, err
		}
		return true, tx.Commit()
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
	return false, tx.Commit()
}
