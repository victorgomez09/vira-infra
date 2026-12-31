package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type RouteStore struct{ db *sql.DB }

func NewRouteStore(db *sql.DB) RouteStore { return RouteStore{db: db} }

type routeTx struct{ tx *sql.Tx }

func (s RouteStore) RouteTransaction(ctx context.Context, fn func(services.RouteTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(routeTx{tx}) })
}

func (s RouteStore) ResetRouteApprovals(ctx context.Context) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := execTx(ctx, tx, `UPDATE nodes SET revision=revision+1 WHERE node_id IN (SELECT node_id FROM route_approvals)`); err != nil {
			return err
		}
		if err := execTx(ctx, tx, `DELETE FROM route_approvals`); err != nil {
			return err
		}
		return execTx(ctx, tx, `DELETE FROM route_drains`)
	})
}

func (s RouteStore) RouteRows(ctx context.Context) ([]models.RouteRow, error) {
	return readRouteRows(ctx, s.db)
}

func (t routeTx) RouteRows(ctx context.Context) ([]models.RouteRow, error) {
	return readRouteRows(ctx, t.tx)
}

func readRouteRows(ctx context.Context, db Reader) ([]models.RouteRow, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.app_id, a.config, p.placement_id, p.node_id, p.status,
		       COALESCE(p.desired_version,a.runtime_version), n.wg_ip, n.last_heartbeat, p.route_draining,
		       EXISTS(SELECT 1 FROM route_deletions d WHERE d.app_id=a.app_id)
		FROM apps a LEFT JOIN placements p ON p.managed_app_id=a.app_id
		LEFT JOIN nodes n ON n.node_id=p.node_id
		WHERE COALESCE(json_extract(a.config, '$.domain'),'') <> '' OR COALESCE(json_extract(a.config, '$.public_port'),0) <> 0
		ORDER BY a.app_id, p.placement_id`)
	return collect(rows, err, func(rows *sql.Rows) (models.RouteRow, error) {
		var row models.RouteRow
		var config, state []byte
		var placement, node, ip sql.NullString
		var version sql.Null[uint32]
		var seen sql.NullInt64
		var draining sql.NullBool
		if err := rows.Scan(&row.AppID, &config, &placement, &node, &state, &version, &ip, &seen, &draining, &row.Deleting); err != nil {
			return row, err
		}
		if err := json.Unmarshal(config, &row.Config); err != nil {
			return row, fmt.Errorf("decode route for %s: %w", row.AppID, err)
		}
		row.PlacementID, row.NodeID, row.NodeIP = placement.String, node.String, ip.String
		row.Version, row.HasVersion = version.V, version.Valid
		row.Draining = draining.Valid && draining.Bool
		if seen.Valid {
			row.LastSeen = time.UnixMilli(seen.Int64)
		}
		if placement.Valid && state != nil && !row.Draining {
			row.Status = &pb.PlacementStatus{}
			if err := protojson.Unmarshal(state, row.Status); err != nil {
				return row, fmt.Errorf("decode status for %s: %w", placement.String, err)
			}
		}
		return row, nil
	})
}

func (t routeTx) Approvals(ctx context.Context) (map[string]models.RouteBackend, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT placement_id, node_id, version, container_id, rejected, request_id FROM route_approvals`)
	list, err := collect(rows, err, func(rows *sql.Rows) (models.RouteBackend, error) {
		var b models.RouteBackend
		err := rows.Scan(&b.Placement, &b.Node, &b.ApprovalVersion, &b.ApprovalContainer, &b.Rejected, &b.ApprovalRequest)
		return b, err
	})
	if err != nil {
		return nil, err
	}
	approvals := make(map[string]models.RouteBackend, len(list))
	for _, b := range list {
		approvals[b.Placement] = b
	}
	return approvals, nil
}

func (t routeTx) DeleteApproval(ctx context.Context, placementID string) error {
	return execTx(ctx, t.tx, `DELETE FROM route_approvals WHERE placement_id=?`, placementID)
}

func (t routeTx) InsertApproval(ctx context.Context, b models.RouteBackend) error {
	return execTx(ctx, t.tx, `INSERT INTO route_approvals(placement_id,node_id,version,container_id,rejected,request_id) VALUES(?,?,?,?,?,?)`,
		b.Placement, b.Node, b.ApprovalVersion, b.ApprovalContainer, b.Rejected, b.ApprovalRequest)
}

func (t routeTx) BumpNodes(ctx context.Context, ids ...string) error {
	return bumpNodes(ctx, t.tx, ids...)
}

func (t routeTx) StartDrain(ctx context.Context, placementID string, now time.Time) (time.Time, error) {
	if err := execTx(ctx, t.tx, `INSERT OR IGNORE INTO route_drains(placement_id,started_at) VALUES(?,?)`, placementID, now.UnixMilli()); err != nil {
		return time.Time{}, err
	}
	var started int64
	err := t.tx.QueryRowContext(ctx, `SELECT started_at FROM route_drains WHERE placement_id=?`, placementID).Scan(&started)
	return time.UnixMilli(started), err
}

func (t routeTx) RemoveDrained(ctx context.Context, placementID string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `DELETE FROM placements WHERE placement_id=? AND route_draining=1`, placementID)
	if err != nil {
		return false, err
	}
	removed, err := result.RowsAffected()
	return removed != 0, err
}

func (t routeTx) DeleteAppWithoutPlacements(ctx context.Context, appID string) error {
	return execTx(ctx, t.tx, `DELETE FROM apps WHERE app_id=? AND NOT EXISTS(SELECT 1 FROM placements WHERE managed_app_id=?)`, appID, appID)
}
