package controlplane

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"sort"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func (s *Server) internalServices(ctx context.Context) ([]*pb.InternalService, error) {
	rows, err := s.mesh.store.db.QueryContext(ctx, `
		SELECT json_extract(a.config,'$.internal_name'), p.node_id, p.status,
		       n.last_heartbeat, m.allocation, p.route_draining
		FROM apps a
		LEFT JOIN placements p ON p.managed_app_id=a.app_id
		LEFT JOIN nodes n ON n.node_id=p.node_id
		LEFT JOIN mesh_nodes m ON m.node_id=p.node_id
		WHERE COALESCE(json_extract(a.config,'$.internal_name'),'')<>''
		  AND NOT EXISTS (SELECT 1 FROM route_deletions d WHERE d.app_id=a.app_id)
		ORDER BY a.app_id,p.placement_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make(map[string]map[string]bool)
	for rows.Next() {
		var name string
		var node sql.NullString
		var raw []byte
		var last, allocation sql.NullInt64
		var draining sql.NullBool
		if err := rows.Scan(&name, &node, &raw, &last, &allocation, &draining); err != nil {
			return nil, err
		}
		if !services.ValidInternalName(name) {
			return nil, fmt.Errorf("invalid stored internal service name %q", name)
		}
		if records[name] == nil {
			records[name] = make(map[string]bool)
		}
		if !node.Valid || !s.secrets.HasNodeToken(node.String) || !last.Valid ||
			time.Since(time.UnixMilli(last.Int64)) > offlineAfter || !allocation.Valid ||
			allocation.Int64 < 0 || allocation.Int64 > 255 || draining.Bool || len(raw) == 0 {
			continue
		}
		subnet := netip.MustParsePrefix(s.mesh.containerSubnet(int(allocation.Int64)))
		status := &pb.PlacementStatus{}
		if err := protojson.Unmarshal(raw, status); err != nil {
			return nil, fmt.Errorf("decode placement status for %s: %w", name, err)
		}
		add := func(value string) {
			ip, err := netip.ParseAddr(value)
			if err == nil && ip.Is4() && subnet.Contains(ip) && ip != subnet.Addr() {
				records[name][ip.String()] = true
			}
		}
		if status.State == "running" && status.HealthStatus == "healthy" {
			add(status.ContainerIp)
		}
		for _, old := range status.PreviousBackends {
			if old.HealthStatus == "healthy" {
				add(old.ContainerIp)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(records))
	for name := range records {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]*pb.InternalService, 0, len(names))
	for _, name := range names {
		service := &pb.InternalService{Name: name}
		for address := range records[name] {
			service.Addresses = append(service.Addresses, address)
		}
		sort.Strings(service.Addresses)
		result = append(result, service)
	}
	return result, nil
}
