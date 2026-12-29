package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

type BuildStore struct{ db *sql.DB }

func NewBuildStore(db *sql.DB) BuildStore { return BuildStore{db: db} }

type buildTx struct{ tx *sql.Tx }

func (s BuildStore) BuildTransaction(ctx context.Context, fn func(services.BuildTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(buildTx{tx}) })
}

func (t buildTx) NodeConnected(ctx context.Context, nodeID, arch string, since time.Time) (bool, error) {
	var connected bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes
		WHERE node_id=? AND arch=? AND last_heartbeat>=?)`, nodeID, arch, since.UnixMilli()).Scan(&connected)
	return connected, err
}

func (t buildTx) RequeueExpiredBuilds(ctx context.Context, now time.Time) error {
	return execTx(ctx, t.tx, requeueExpiredBuilds, now.UnixMilli())
}

func (t buildTx) NodeBuilding(ctx context.Context, nodeID string) (bool, error) {
	var busy bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM builds WHERE status='building' AND node_id=?)`, nodeID).Scan(&busy)
	return busy, err
}

func (t buildTx) NextQueued(ctx context.Context, registry, arch string, sourceSelection bool) (*models.QueuedBuild, error) {
	build := &models.QueuedBuild{}
	var manifest []byte
	err := t.tx.QueryRowContext(ctx, `SELECT build_id,repository,revision,image,manifest FROM builds
		WHERE status='queued' AND registry=? AND arch=? AND
		(? OR (revision<>'' AND COALESCE(json_extract(manifest, '$.source.path'),'') IN ('','.')))
		ORDER BY created_at,build_id LIMIT 1`,
		registry, arch, sourceSelection).Scan(&build.ID, &build.Repository, &build.Revision, &build.Image, &manifest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(manifest, &build.Manifest); err != nil {
		return nil, err
	}
	return build, nil
}

func (t buildTx) StartBuild(ctx context.Context, id, nodeID, lease, artifact string, until time.Time) error {
	return execTx(ctx, t.tx, `UPDATE builds SET status='building',node_id=?,lease=?,lease_until=?,artifact=?
		WHERE build_id=? AND status='queued'`, nodeID, lease, until.UnixMilli(), artifact, id)
}

func (s BuildStore) RenewLease(ctx context.Context, id, nodeID, lease string, now, until time.Time) (bool, error) {
	return s.updatedOne(s.db.ExecContext(ctx, `UPDATE builds SET lease_until=?
		WHERE build_id=? AND node_id=? AND lease=? AND status='building' AND lease_until>=?`,
		until.UnixMilli(), id, nodeID, lease, now.UnixMilli()))
}

func (s BuildStore) FinishLease(ctx context.Context, id, nodeID, lease, state, failure string, now time.Time) (bool, error) {
	return s.updatedOne(s.db.ExecContext(ctx, `UPDATE builds SET status=?,error=?,
		published_at=CASE WHEN ?='published' THEN ? ELSE NULL END
		WHERE build_id=? AND node_id=? AND lease=? AND status='building' AND lease_until>=?`,
		state, failure, state, now.UnixMilli(), id, nodeID, lease, now.UnixMilli()))
}

func (s BuildStore) updatedOne(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func (s BuildStore) LeaseStatus(ctx context.Context, id, nodeID, lease string) (string, error) {
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM builds WHERE build_id=? AND node_id=? AND lease=?`,
		id, nodeID, lease).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}
