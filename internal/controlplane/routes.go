package controlplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type routeBackend struct {
	placement, node, container string
	version                    uint32
	address                    string
	approve                    bool
	approvalContainer          string
	approvalVersion            uint32
	approvalRequest            string
	rejected                   bool
}

type applicationRoute struct {
	id, domain  string
	protocol    string
	publicPort  uint32
	backends    []routeBackend
	draining    []routeDrain
	withdrawals []routeBackend
	deleting    bool
}

type routeDrain struct {
	placement, node string
}

const routeDrainDelay = 15 * time.Second

func (s *Store) ResetRouteApprovals(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE nodes SET revision=revision+1 WHERE node_id IN (SELECT node_id FROM route_approvals)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM route_approvals`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM route_drains`); err != nil {
		return err
	}
	return tx.Commit()
}

func readRoutes(ctx context.Context, db repository.Reader, now time.Time) ([]applicationRoute, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT a.app_id, a.config, p.placement_id, p.node_id, p.status,
		       COALESCE(p.desired_version,a.config_version), n.wg_ip, n.last_heartbeat, p.route_draining,
		       EXISTS(SELECT 1 FROM route_deletions d WHERE d.app_id=a.app_id)
		FROM apps a LEFT JOIN placements p ON p.managed_app_id=a.app_id
		LEFT JOIN nodes n ON n.node_id=p.node_id
		WHERE COALESCE(json_extract(a.config, '$.domain'),'') <> '' OR COALESCE(json_extract(a.config, '$.public_port'),0) <> 0
		ORDER BY a.app_id, p.placement_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routes := []applicationRoute{}
	for rows.Next() {
		var id string
		var config, state []byte
		var placement, node, ip sql.NullString
		var version sql.Null[uint32]
		var seen sql.NullInt64
		var draining sql.NullBool
		var deleting bool
		if err := rows.Scan(&id, &config, &placement, &node, &state, &version, &ip, &seen, &draining, &deleting); err != nil {
			return nil, err
		}
		if len(routes) == 0 || routes[len(routes)-1].id != id {
			var cfg models.AppConfig
			if err := json.Unmarshal(config, &cfg); err != nil {
				return nil, fmt.Errorf("decode route for %s: %w", id, err)
			}
			if !services.ValidTransport(cfg.TransportProtocol, cfg.InternalPort, cfg.HealthPort, cfg.PublicPort, cfg.Domain) ||
				(cfg.Domain != "" && !services.ValidDomain(cfg.Domain)) {
				return nil, fmt.Errorf("invalid stored domain for app %s", id)
			}
			protocol := cfg.TransportProtocol
			if cfg.PublicPort != 0 && protocol == "" {
				protocol = "tcp"
			}
			routes = append(routes, applicationRoute{id: id, domain: cfg.Domain, protocol: protocol, publicPort: cfg.PublicPort, deleting: deleting})
		}
		if draining.Valid && draining.Bool {
			routes[len(routes)-1].draining = append(routes[len(routes)-1].draining, routeDrain{placement.String, node.String})
			continue
		}
		if !placement.Valid || state == nil || !seen.Valid || now.Sub(time.UnixMilli(seen.Int64)) > offlineAfter {
			continue
		}
		status := &pb.PlacementStatus{}
		if err := protojson.Unmarshal(state, status); err != nil {
			return nil, fmt.Errorf("decode status for %s: %w", placement.String, err)
		}
		backend := routeBackend{placement: placement.String, node: node.String}
		var port uint32
		if status.State == "running" && status.HealthStatus == "healthy" &&
			version.Valid && status.ObservedConfigVersion == version.V && status.HostPort > 0 && status.ContainerId != "" {
			backend.container, backend.version, port = status.ContainerId, version.V, status.HostPort
			backend.approve = status.RolloutInProgress && len(status.PreviousBackends) > 0 && status.ReadyRequestId != ""
			backend.approvalContainer, backend.approvalVersion = status.ContainerId, version.V
			backend.approvalRequest = status.ReadyRequestId
		} else {
			for _, old := range status.PreviousBackends {
				if old.HealthStatus == "healthy" && old.HostPort > 0 && old.ContainerId != "" {
					backend.container, backend.version, port = old.ContainerId, old.ConfigVersion, old.HostPort
					break
				}
			}
			if port != 0 && version.Valid && status.RollbackContainerId != "" && status.RollbackRequestId != "" {
				backend.approve, backend.rejected = true, true
				backend.approvalContainer, backend.approvalVersion = status.RollbackContainerId, version.V
				backend.approvalRequest = status.RollbackRequestId
			}
		}
		if port == 0 || port > 65535 {
			if status.RollbackContainerId != "" && status.RollbackRequestId != "" && version.Valid {
				routes[len(routes)-1].withdrawals = append(routes[len(routes)-1].withdrawals, routeBackend{
					placement: placement.String, node: node.String, approve: true, rejected: true,
					approvalContainer: status.RollbackContainerId, approvalVersion: version.V,
					approvalRequest: status.RollbackRequestId,
				})
			}
			continue
		}
		if net.ParseIP(ip.String) == nil {
			return nil, fmt.Errorf("invalid node IP for placement %s", placement.String)
		}
		backend.address = net.JoinHostPort(ip.String, strconv.Itoa(int(port)))
		routes[len(routes)-1].backends = append(routes[len(routes)-1].backends, backend)
	}
	return routes, rows.Err()
}

func (s *Store) approveRoutes(ctx context.Context, applied []applicationRoute, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readRoutes(ctx, tx, now)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, applied) {
		return fmt.Errorf("routes changed while proxy configuration was being applied")
	}
	wanted := make(map[string]routeBackend)
	agentsChanged := false
	placementsRemoved := false
	for _, route := range current {
		for _, b := range route.backends {
			if b.approve {
				wanted[b.placement] = b
			}
		}
		for _, b := range route.withdrawals {
			wanted[b.placement] = b
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT placement_id, node_id, version, container_id, rejected, request_id FROM route_approvals`)
	if err != nil {
		return err
	}
	existing := make(map[string]routeBackend)
	for rows.Next() {
		var b routeBackend
		if err := rows.Scan(&b.placement, &b.node, &b.approvalVersion, &b.approvalContainer, &b.rejected, &b.approvalRequest); err != nil {
			rows.Close()
			return err
		}
		existing[b.placement] = b
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for id, old := range existing {
		b, ok := wanted[id]
		if ok && old.node == b.node && old.approvalVersion == b.approvalVersion && old.approvalContainer == b.approvalContainer && old.rejected == b.rejected && old.approvalRequest == b.approvalRequest {
			delete(wanted, id)
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM route_approvals WHERE placement_id=?`, id); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, old.node); err != nil {
			return err
		}
		agentsChanged = true
	}
	for _, b := range wanted {
		if _, err := tx.ExecContext(ctx, `INSERT INTO route_approvals(placement_id,node_id,version,container_id,rejected,request_id) VALUES(?,?,?,?,?,?)`,
			b.placement, b.node, b.approvalVersion, b.approvalContainer, b.rejected, b.approvalRequest); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, b.node); err != nil {
			return err
		}
		agentsChanged = true
	}
	for _, route := range current {
		for _, drain := range route.draining {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO route_drains(placement_id,started_at) VALUES(?,?)`, drain.placement, now.UnixMilli()); err != nil {
				return err
			}
			var started int64
			if err := tx.QueryRowContext(ctx, `SELECT started_at FROM route_drains WHERE placement_id=?`, drain.placement).Scan(&started); err != nil {
				return err
			}
			if now.Sub(time.UnixMilli(started)) < routeDrainDelay {
				continue
			}
			result, err := tx.ExecContext(ctx, `DELETE FROM placements WHERE placement_id=? AND route_draining=1`, drain.placement)
			if err != nil {
				return err
			}
			removed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			placementsRemoved = placementsRemoved || removed != 0
			if err := bumpNodes(ctx, tx, drain.node); err != nil {
				return err
			}
			agentsChanged = true
		}
		if route.deleting {
			var remaining bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM placements WHERE managed_app_id=?)`, route.id).Scan(&remaining); err != nil {
				return err
			}
			if !remaining {
				if _, err := tx.ExecContext(ctx, `DELETE FROM apps WHERE app_id=?`, route.id); err != nil {
					return err
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if placementsRemoved {
		s.notifyScheduler()
	}
	if agentsChanged {
		s.notifyAgents()
	}
	return nil
}
