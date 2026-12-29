package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type NodeStore struct {
	db     *sql.DB
	notify func()
}

func NewNodeStore(db *sql.DB, notify func()) *NodeStore {
	return &NodeStore{db: db, notify: notify}
}

func (s *NodeStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *NodeStore) Handshake(ctx context.Context, h *pb.Handshake, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous int64
	err = tx.QueryRowContext(ctx, `SELECT last_heartbeat FROM nodes WHERE node_id=?`, h.NodeId).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	lost := err == nil && now.Sub(time.UnixMilli(previous)) > services.JobNodeLostAfter
	_, err = tx.ExecContext(ctx, `
		INSERT INTO nodes (node_id, hostname, wg_ip, arch, last_heartbeat, self_fencing, route_coordination, tcp_health, l4_services, jobs, image_pull)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET hostname=excluded.hostname, wg_ip=excluded.wg_ip,
			arch=excluded.arch, last_heartbeat=excluded.last_heartbeat, self_fencing=excluded.self_fencing,
			route_coordination=excluded.route_coordination, tcp_health=excluded.tcp_health, l4_services=excluded.l4_services, jobs=excluded.jobs, image_pull=excluded.image_pull, metrics=NULL`,
		h.NodeId, h.Hostname, h.WgIp, h.Arch, now.UnixMilli(), h.SelfFencing, h.RouteCoordination, h.TcpHealth, h.L4Services, h.Jobs, h.ImagePull)
	if err != nil {
		return err
	}
	if !h.Jobs || lost {
		if _, err := tx.ExecContext(ctx, `UPDATE job_runs SET status='uncertain',updated_at=?
			WHERE node_id=? AND status IN ('assigned','running')`, now.UnixMilli(), h.NodeId); err != nil {
			return err
		}
		if !h.ImagePull {
			if _, err := tx.ExecContext(ctx, `UPDATE job_runs SET status='uncertain',updated_at=?
				WHERE node_id=? AND status IN ('assigned','running') AND json_extract(spec,'$.pull_image')=1`, now.UnixMilli(), h.NodeId); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE placements SET status=NULL WHERE node_id=?`, h.NodeId); err != nil {
		return err
	}
	return commitAndNotify(tx, s.notify)
}

func (s *NodeStore) Heartbeat(ctx context.Context, nodeID string, h *pb.Heartbeat, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var metrics []byte
	if h.Metrics != nil {
		metrics, err = (protojson.MarshalOptions{UseProtoNames: true}).Marshal(h.Metrics)
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE nodes SET last_heartbeat=?, metrics=? WHERE node_id=?`,
		now.UnixMilli(), metrics, nodeID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE placements SET status=NULL WHERE node_id=?`, nodeID); err != nil {
		return err
	}
	for _, p := range h.Placements {
		if p.GetStatus() == nil {
			continue
		}
		observed, err := protojson.Marshal(p.Status)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE placements SET status=? WHERE node_id=? AND placement_id=?`,
			observed, nodeID, p.PlacementId); err != nil {
			return err
		}
	}
	return commitAndNotify(tx, s.notify)
}

func (s *NodeStore) Nodes(ctx context.Context) ([]models.Node, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT node_id, hostname, wg_ip, arch, last_heartbeat, metrics FROM nodes ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := []models.Node{}
	for rows.Next() {
		var n models.Node
		var last int64
		var metrics []byte
		if err := rows.Scan(&n.ID, &n.Hostname, &n.WGIP, &n.Arch, &last, &metrics); err != nil {
			return nil, err
		}
		n.Metrics = metrics
		n.LastHeartbeatAt = time.UnixMilli(last).UTC()
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}
