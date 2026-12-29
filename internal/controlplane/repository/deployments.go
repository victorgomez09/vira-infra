package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

type DeploymentStore struct{ db *sql.DB }

func NewDeploymentStore(db *sql.DB) DeploymentStore { return DeploymentStore{db: db} }

type deploymentTx struct{ tx *sql.Tx }

func (s DeploymentStore) DeploymentTransaction(ctx context.Context, fn func(services.DeploymentTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(deploymentTx{tx}) })
}

func (t deploymentTx) Target(ctx context.Context, appID string) (models.DeploymentTarget, error) {
	var target models.DeploymentTarget
	var raw []byte
	err := t.tx.QueryRowContext(ctx, `SELECT config,config_version,
		EXISTS(SELECT 1 FROM app_scheduling WHERE app_id=apps.app_id),
		EXISTS(SELECT 1 FROM route_deletions WHERE app_id=apps.app_id)
		FROM apps WHERE app_id=?`, appID).Scan(&raw, &target.Version, &target.Automatic, &target.Deleting)
	if errors.Is(err, sql.ErrNoRows) {
		return target, models.ErrAppNotFound
	}
	if err != nil {
		return target, err
	}
	return target, json.Unmarshal(raw, &target.Config)
}

func (t deploymentTx) HasActive(ctx context.Context, appID string) (bool, error) {
	var active bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM builds
		WHERE app_id=? AND status IN ('queued','building','published'))`, appID).Scan(&active)
	return active, err
}

func (t deploymentTx) HasReplicaWithoutImagePull(ctx context.Context, appID string) (bool, error) {
	var unsupported bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM placements p
		JOIN nodes n ON n.node_id=p.node_id WHERE p.managed_app_id=? AND n.image_pull=0
		UNION ALL SELECT 1 FROM pending_app_replicas p JOIN nodes n ON n.node_id=p.node_id
		WHERE p.app_id=? AND n.image_pull=0)`, appID, appID).Scan(&unsupported)
	return unsupported, err
}

func (t deploymentTx) LatestBuiltImage(ctx context.Context, appID, image string) (string, error) {
	var latest string
	err := t.tx.QueryRowContext(ctx, `SELECT artifact FROM builds
		WHERE app_id=? AND build_requested=1 AND image=? AND published_at IS NOT NULL
		AND artifact IS NOT NULL AND artifact<>''
		ORDER BY published_at DESC,rowid DESC LIMIT 1`, appID, image).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return latest, err
}

func (t deploymentTx) Insert(ctx context.Context, d models.NewDeployment) error {
	manifest, err := json.Marshal(d.Manifest)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO builds
		(build_id,slug,manifest,repository,revision,image,registry,arch,status,app_id,expected_version,created_at,artifact,build_requested)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		d.ID, d.Slug, manifest, d.Manifest.Source.Repository, d.Manifest.Source.Revision, d.Image, d.Registry,
		d.Arch, d.Status, d.AppID, d.ExpectedVersion, d.CreatedAt.UnixMilli(), d.Artifact, d.Build)
	var dbErr *sqlite.Error
	if errors.As(err, &dbErr) && dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE {
		return models.ErrDeploymentActive
	}
	return err
}

func (s DeploymentStore) Deployment(ctx context.Context, id string) (models.Deployment, error) {
	d := models.Deployment{ID: id}
	var failure, appID sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT status,COALESCE(artifact,''),error,app_id,build_requested FROM builds WHERE build_id=?`, id).
		Scan(&d.Status, &d.Image, &failure, &appID, &d.Build)
	if errors.Is(err, sql.ErrNoRows) {
		return d, models.ErrDeploymentNotFound
	}
	d.Error, d.AppID = failure.String, appID.String
	return d, err
}

func (s DeploymentStore) Deployments(ctx context.Context, appID string, limit, offset int) ([]models.Deployment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT build_id,status,COALESCE(artifact,''),COALESCE(error,''),build_requested,created_at,published_at
		FROM builds WHERE app_id=? ORDER BY created_at DESC,build_id DESC LIMIT ? OFFSET ?`, appID, limit, offset)
	return collect(rows, err, func(rows *sql.Rows) (models.Deployment, error) {
		d := models.Deployment{AppID: appID}
		var created int64
		var published sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Status, &d.Image, &d.Error, &d.Build, &created, &published); err != nil {
			return d, err
		}
		d.CreatedAt = time.UnixMilli(created).UTC()
		if published.Valid {
			at := time.UnixMilli(published.Int64).UTC()
			d.PublishedAt = &at
		}
		return d, nil
	})
}

const requeueExpiredBuilds = `UPDATE builds SET status='queued',node_id=NULL,lease=NULL,lease_until=NULL
	WHERE status='building' AND lease_until<?`

func (s DeploymentStore) RequeueExpiredBuilds(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, requeueExpiredBuilds, now.UnixMilli())
	return err
}

func (s DeploymentStore) NextPublished(ctx context.Context) (*models.PublishedDeployment, error) {
	next := &models.PublishedDeployment{}
	err := s.db.QueryRowContext(ctx, `SELECT build_id,artifact,app_id,expected_version
		FROM builds WHERE status='published' ORDER BY created_at,build_id LIMIT 1`).
		Scan(&next.ID, &next.Artifact, &next.AppID, &next.ExpectedVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return next, nil
}

func (s DeploymentStore) FailPublished(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE builds SET status='failed',error=?
		WHERE build_id=? AND status='published'`, reason, id)
	return err
}
