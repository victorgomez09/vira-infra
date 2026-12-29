package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

type MeshStore struct{ db *sql.DB }

func NewMeshStore(db *sql.DB) MeshStore { return MeshStore{db: db} }

type meshTx struct{ tx *sql.Tx }

func (s MeshStore) PersistPools(ctx context.Context, nodePool, containerPool string) (string, string, error) {
	_, err := s.db.ExecContext(ctx, `INSERT INTO mesh_config (singleton, node_pool, container_pool)
		VALUES (1, ?, ?) ON CONFLICT(singleton) DO NOTHING`, nodePool, containerPool)
	if err != nil {
		return "", "", fmt.Errorf("persist mesh pools: %w", err)
	}
	var nodes, containers string
	if err := s.db.QueryRowContext(ctx, `SELECT node_pool, container_pool FROM mesh_config WHERE singleton=1`).
		Scan(&nodes, &containers); err != nil {
		return "", "", fmt.Errorf("read mesh pools: %w", err)
	}
	return nodes, containers, nil
}

func (s MeshStore) MeshTransaction(ctx context.Context, fn func(services.MeshTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(meshTx{tx}) })
}

func (s MeshStore) NodeAllocation(ctx context.Context, nodeID string) (int, bool, error) {
	return scanAllocation(s.db.QueryRowContext(ctx, `SELECT allocation FROM mesh_nodes WHERE node_id=?`, nodeID))
}

func (t meshTx) Allocation(ctx context.Context, nodeID string) (int, bool, error) {
	return scanAllocation(t.tx.QueryRowContext(ctx, `SELECT allocation FROM mesh_nodes WHERE node_id=?`, nodeID))
}

func scanAllocation(row *sql.Row) (int, bool, error) {
	var allocation int
	err := row.Scan(&allocation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return allocation, err == nil, err
}

func (t meshTx) KeyOwner(ctx context.Context, publicKey string) (string, error) {
	var owner string
	err := t.tx.QueryRowContext(ctx, `SELECT node_id FROM mesh_nodes WHERE public_key=?`, publicKey).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

func (t meshTx) Allocations(ctx context.Context) ([]int, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT allocation FROM mesh_nodes ORDER BY allocation`)
	return collect(rows, err, func(rows *sql.Rows) (int, error) {
		var n int
		err := rows.Scan(&n)
		return n, err
	})
}

func (t meshTx) InsertMeshNode(ctx context.Context, node models.MeshPeerRecord) error {
	return execTx(ctx, t.tx, `INSERT INTO mesh_nodes (node_id, allocation, public_key, endpoint) VALUES (?, ?, ?, ?)`,
		node.NodeID, node.Allocation, node.PublicKey, node.Endpoint)
}

func (t meshTx) UpdateMeshNode(ctx context.Context, nodeID, publicKey, endpoint string) error {
	return execTx(ctx, t.tx, `UPDATE mesh_nodes SET public_key=?, endpoint=? WHERE node_id=?`, publicKey, endpoint, nodeID)
}

func (t meshTx) Peers(ctx context.Context, excludedNodeID string) ([]models.MeshPeerRecord, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT node_id, allocation, public_key, endpoint FROM mesh_nodes WHERE node_id<>? ORDER BY node_id`, excludedNodeID)
	return collect(rows, err, func(rows *sql.Rows) (models.MeshPeerRecord, error) {
		var p models.MeshPeerRecord
		err := rows.Scan(&p.NodeID, &p.Allocation, &p.PublicKey, &p.Endpoint)
		return p, err
	})
}

func (s MeshStore) ServiceRows(ctx context.Context) ([]models.ServiceRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT json_extract(a.config,'$.internal_name'), p.node_id, p.status,
		       n.last_heartbeat, m.allocation, p.route_draining
		FROM apps a
		LEFT JOIN placements p ON p.managed_app_id=a.app_id
		LEFT JOIN nodes n ON n.node_id=p.node_id
		LEFT JOIN mesh_nodes m ON m.node_id=p.node_id
		WHERE COALESCE(json_extract(a.config,'$.internal_name'),'')<>''
		  AND NOT EXISTS (SELECT 1 FROM route_deletions d WHERE d.app_id=a.app_id)
		ORDER BY a.app_id,p.placement_id`)
	return collect(rows, err, func(rows *sql.Rows) (models.ServiceRow, error) {
		var row models.ServiceRow
		var node sql.NullString
		var last, allocation sql.NullInt64
		var draining sql.NullBool
		if err := rows.Scan(&row.Name, &node, &row.Status, &last, &allocation, &draining); err != nil {
			return row, err
		}
		row.NodeID, row.Draining = node.String, draining.Bool
		row.Allocation, row.Allocated = int(allocation.Int64), allocation.Valid
		if last.Valid {
			row.LastSeen = time.UnixMilli(last.Int64)
		}
		return row, nil
	})
}
