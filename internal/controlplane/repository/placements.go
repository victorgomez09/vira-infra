package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type PlacementStore struct {
	db     *sql.DB
	notify func()
}

func NewPlacementStore(db *sql.DB, notify func()) *PlacementStore {
	return &PlacementStore{db: db, notify: notify}
}

func (s *PlacementStore) Snapshot(ctx context.Context, nodeID string, after *uint64, observed bool) (*models.NodeSnapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	update := &pb.DesiredStateUpdate{}
	var routeCoordination, selfFencing, tcpHealth, l4Services, imagePull bool
	if err := tx.QueryRowContext(ctx, `SELECT revision, route_coordination, self_fencing, tcp_health, l4_services, image_pull FROM nodes WHERE node_id=?`, nodeID).Scan(&update.Revision, &routeCoordination, &selfFencing, &tcpHealth, &l4Services, &imagePull); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, models.ErrNodeNotFound
		}
		return nil, err
	}
	if after != nil && update.Revision == *after {
		return nil, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT p.placement_id, p.app_id, p.spec, p.status,
		       CASE WHEN p.desired_version IS NULL THEN a.config ELSE r.config END,
		       COALESCE(p.desired_version, a.runtime_version), p.desired_version,
		       (COALESCE(json_extract(a.config, '$.domain'),'')<>'' OR COALESCE(json_extract(a.config,'$.public_port'),0)<>0), ra.container_id, ra.node_id, ra.version, ra.rejected, ra.request_id
		FROM placements p LEFT JOIN apps a ON a.app_id=p.managed_app_id
		LEFT JOIN app_revisions r ON r.app_id=p.managed_app_id AND r.version=p.desired_version
		LEFT JOIN route_approvals ra ON ra.placement_id=p.placement_id
		WHERE p.node_id=? ORDER BY p.placement_id`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	managed := make(map[string]models.SecretVersion)
	for rows.Next() {
		p := &pb.Placement{NodeId: nodeID, Spec: &pb.PlacementSpec{}}
		var spec, state, config []byte
		var version sql.Null[uint32]
		var desiredVersion sql.Null[uint32]
		var approvedID, approvedNode, approvedRequest sql.NullString
		var routed bool
		var approvedVersion sql.Null[uint32]
		var rejected sql.NullBool
		if err := rows.Scan(&p.PlacementId, &p.AppId, &spec, &state, &config, &version, &desiredVersion, &routed, &approvedID, &approvedNode, &approvedVersion, &rejected, &approvedRequest); err != nil {
			return nil, err
		}
		if version.Valid {
			managed[p.PlacementId] = models.SecretVersion{AppID: p.AppId, Version: desiredVersion.V}
			var app models.AppConfig
			if err := json.Unmarshal(config, &app); err != nil {
				return nil, fmt.Errorf("decode placement %q application config: %w", p.PlacementId, err)
			}
			p.Spec = &pb.PlacementSpec{
				AppSlug: app.Slug, Image: app.Image, ConfigVersion: version.V,
				InternalPort: app.InternalPort, HealthPath: app.HealthPath,
				HealthProtocol:    app.HealthProtocol,
				HealthPort:        app.HealthPort,
				TransportProtocol: app.TransportProtocol,
				CpuMillicores:     app.CPUMillicores, MemoryBytes: app.MemoryBytes, EnvVars: app.EnvVars, PullImage: app.PullImage,
			}
			for _, volume := range app.Volumes {
				p.Spec.Volumes = append(p.Spec.Volumes, &pb.VolumeMount{
					ContainerPath: volume.ContainerPath, ReadOnly: volume.ReadOnly, VolumeName: volume.Name,
				})
			}
			p.Spec.RouteManaged = routed
			if app.RequiresL4() && p.Spec.TransportProtocol == "" {
				p.Spec.TransportProtocol = "tcp"
			} else if !app.RequiresL4() {
				p.Spec.TransportProtocol = ""
			}
			if p.Spec.RouteManaged && (!routeCoordination || !selfFencing) && !observed {
				return nil, fmt.Errorf("%w: %s", models.ErrRouteNode, nodeID)
			}
			if p.Spec.RouteManaged && approvedID.Valid && approvedNode.String == nodeID && approvedVersion.Valid && approvedVersion.V == version.V {
				if rejected.Valid && rejected.Bool {
					p.Spec.RouteRejectedContainerId = approvedID.String
					p.Spec.RouteRejectedRequestId = approvedRequest.String
				} else {
					p.Spec.RouteApprovedContainerId = approvedID.String
					p.Spec.RouteApprovedRequestId = approvedRequest.String
				}
			}
		} else if err := protojson.Unmarshal(spec, p.Spec); err != nil {
			return nil, fmt.Errorf("decode placement %q spec: %w", p.PlacementId, err)
		}
		if p.Spec.PullImage && !imagePull && !observed {
			return nil, fmt.Errorf("node %s does not support image refresh", nodeID)
		}
		if p.Spec.HealthProtocol == "tcp" && !tcpHealth && !observed {
			return nil, fmt.Errorf("node %s does not support TCP health checks", nodeID)
		}
		if (p.Spec.TransportProtocol == "udp" || p.Spec.HealthPort != 0 || (p.Spec.RouteManaged && p.Spec.TransportProtocol != "")) && !l4Services && !observed {
			return nil, fmt.Errorf("node %s does not support L4 services", nodeID)
		}
		if observed && state != nil {
			p.Status = &pb.PlacementStatus{}
			if err := protojson.Unmarshal(state, p.Status); err != nil {
				return nil, fmt.Errorf("decode placement %q status: %w", p.PlacementId, err)
			}
		}
		update.Placements = append(update.Placements, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := &models.NodeSnapshot{Update: update, Managed: managed}
	if !observed {
		result.Secrets, err = NodeSecrets(ctx, tx, nodeID)
		if err != nil {
			return nil, err
		}
	}
	return result, tx.Commit()
}

func (s *PlacementStore) ReplacePlacements(ctx context.Context, nodeID string, placements []*pb.Placement) (uint64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var l4Services bool
	if err := tx.QueryRowContext(ctx, `SELECT l4_services FROM nodes WHERE node_id=?`, nodeID).Scan(&l4Services); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, models.ErrNodeNotFound
		}
		return 0, err
	}
	for _, placement := range placements {
		if (placement.Spec.TransportProtocol == "udp" || placement.Spec.HealthPort != 0 ||
			(placement.Spec.RouteManaged && placement.Spec.TransportProtocol != "")) && !l4Services {
			return 0, models.ErrL4Node
		}
	}
	var revision uint64
	if err := tx.QueryRowContext(ctx, `UPDATE nodes SET revision=revision+1 WHERE node_id=? RETURNING revision`,
		nodeID).Scan(&revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, models.ErrNodeNotFound
		}
		return 0, err
	}
	keep := make([]string, 0, len(placements))
	for _, p := range placements {
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_app_replicas WHERE placement_id=?)`, p.PlacementId).Scan(&pending); err != nil {
			return 0, err
		}
		if pending {
			return 0, fmt.Errorf("%w: %s", models.ErrPlacementTaken, p.PlacementId)
		}
		spec, err := protojson.Marshal(p.Spec)
		if err != nil {
			return 0, err
		}
		var storedID string
		err = tx.QueryRowContext(ctx, `
			INSERT INTO placements (placement_id, node_id, app_id, spec) VALUES (?, ?, ?, ?)
			ON CONFLICT(placement_id) DO UPDATE SET app_id=excluded.app_id, spec=excluded.spec,
				status=CASE WHEN placements.app_id=excluded.app_id THEN placements.status END
				WHERE placements.node_id=excluded.node_id AND placements.managed_app_id IS NULL
			RETURNING placement_id`, p.PlacementId, nodeID, p.AppId, spec).Scan(&storedID)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("%w: %s", models.ErrPlacementTaken, p.PlacementId)
		}
		if err != nil {
			return 0, err
		}
		keep = append(keep, storedID)
	}
	ids, err := json.Marshal(keep)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM placements WHERE node_id=? AND managed_app_id IS NULL
			AND placement_id NOT IN (SELECT value FROM json_each(?))`,
		nodeID, string(ids)); err != nil {
		return 0, err
	}
	return revision, commitAndNotify(tx, s.notify)
}
