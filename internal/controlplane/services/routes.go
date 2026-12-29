package services

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

const routeDrainDelay = 15 * time.Second

type RouteTx interface {
	RouteRows(context.Context) ([]models.RouteRow, error)
	Approvals(context.Context) (map[string]models.RouteBackend, error)
	DeleteApproval(ctx context.Context, placementID string) error
	InsertApproval(context.Context, models.RouteBackend) error
	BumpNodes(ctx context.Context, ids ...string) error
	// StartDrain records the drain once and returns when it began.
	StartDrain(ctx context.Context, placementID string, now time.Time) (time.Time, error)
	RemoveDrained(ctx context.Context, placementID string) (bool, error)
	DeleteAppWithoutPlacements(ctx context.Context, appID string) error
}

type RouteRepository interface {
	RouteRows(context.Context) ([]models.RouteRow, error)
	RouteTransaction(context.Context, func(RouteTx) error) error
	ResetRouteApprovals(context.Context) error
}

type RouteSignals interface {
	NotifyScheduler()
	NotifyAgents()
}

type Routes struct {
	repo    RouteRepository
	signals RouteSignals
}

func NewRoutes(repo RouteRepository, signals RouteSignals) Routes {
	return Routes{repo: repo, signals: signals}
}

func (s Routes) Reset(ctx context.Context) error {
	return s.repo.ResetRouteApprovals(ctx)
}

// Current lists the public routes and the healthy backends that may serve them.
func (s Routes) Current(ctx context.Context, now time.Time) ([]models.Route, error) {
	rows, err := s.repo.RouteRows(ctx)
	if err != nil {
		return nil, err
	}
	return buildRoutes(rows, now)
}

func buildRoutes(rows []models.RouteRow, now time.Time) ([]models.Route, error) {
	routes := []models.Route{}
	for _, row := range rows {
		id := row.AppID
		if len(routes) == 0 || routes[len(routes)-1].ID != id {
			cfg := row.Config
			if !ValidTransport(cfg.TransportProtocol, cfg.InternalPort, cfg.HealthPort, cfg.PublicPort, cfg.Domain) ||
				(cfg.Domain != "" && !ValidDomain(cfg.Domain)) {
				return nil, fmt.Errorf("invalid stored domain for app %s", id)
			}
			protocol := cfg.TransportProtocol
			if cfg.PublicPort != 0 && protocol == "" {
				protocol = "tcp"
			}
			routes = append(routes, models.Route{ID: id, Domain: cfg.Domain, Protocol: protocol, PublicPort: cfg.PublicPort, Deleting: row.Deleting})
		}
		route := &routes[len(routes)-1]
		if row.Draining {
			route.Draining = append(route.Draining, models.RouteDrain{Placement: row.PlacementID, Node: row.NodeID})
			continue
		}
		status := row.Status
		if row.PlacementID == "" || status == nil || row.LastSeen.IsZero() || now.Sub(row.LastSeen) > OfflineAfter {
			continue
		}
		backend := models.RouteBackend{Placement: row.PlacementID, Node: row.NodeID}
		var port uint32
		if status.State == "running" && status.HealthStatus == "healthy" &&
			row.HasVersion && status.ObservedConfigVersion == row.Version && status.HostPort > 0 && status.ContainerId != "" {
			backend.Container, backend.Version, port = status.ContainerId, row.Version, status.HostPort
			backend.Approve = status.RolloutInProgress && len(status.PreviousBackends) > 0 && status.ReadyRequestId != ""
			backend.ApprovalContainer, backend.ApprovalVersion = status.ContainerId, row.Version
			backend.ApprovalRequest = status.ReadyRequestId
		} else {
			for _, old := range status.PreviousBackends {
				if old.HealthStatus == "healthy" && old.HostPort > 0 && old.ContainerId != "" {
					backend.Container, backend.Version, port = old.ContainerId, old.ConfigVersion, old.HostPort
					break
				}
			}
			if port != 0 && row.HasVersion && status.RollbackContainerId != "" && status.RollbackRequestId != "" {
				backend.Approve, backend.Rejected = true, true
				backend.ApprovalContainer, backend.ApprovalVersion = status.RollbackContainerId, row.Version
				backend.ApprovalRequest = status.RollbackRequestId
			}
		}
		if port == 0 || port > 65535 {
			if status.RollbackContainerId != "" && status.RollbackRequestId != "" && row.HasVersion {
				route.Withdrawals = append(route.Withdrawals, models.RouteBackend{
					Placement: row.PlacementID, Node: row.NodeID, Approve: true, Rejected: true,
					ApprovalContainer: status.RollbackContainerId, ApprovalVersion: row.Version,
					ApprovalRequest: status.RollbackRequestId,
				})
			}
			continue
		}
		if net.ParseIP(row.NodeIP) == nil {
			return nil, fmt.Errorf("invalid node IP for placement %s", row.PlacementID)
		}
		backend.Address = net.JoinHostPort(row.NodeIP, strconv.Itoa(int(port)))
		route.Backends = append(route.Backends, backend)
	}
	return routes, nil
}

// Approve lets agents retire containers once the proxy serves exactly the applied routes.
func (s Routes) Approve(ctx context.Context, applied []models.Route, now time.Time) error {
	agentsChanged := false
	placementsRemoved := false
	err := s.repo.RouteTransaction(ctx, func(tx RouteTx) error {
		rows, err := tx.RouteRows(ctx)
		if err != nil {
			return err
		}
		current, err := buildRoutes(rows, now)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, applied) {
			return fmt.Errorf("routes changed while proxy configuration was being applied")
		}
		wanted := make(map[string]models.RouteBackend)
		for _, route := range current {
			for _, b := range route.Backends {
				if b.Approve {
					wanted[b.Placement] = b
				}
			}
			for _, b := range route.Withdrawals {
				wanted[b.Placement] = b
			}
		}
		existing, err := tx.Approvals(ctx)
		if err != nil {
			return err
		}
		for id, old := range existing {
			b, ok := wanted[id]
			if ok && old.Node == b.Node && old.ApprovalVersion == b.ApprovalVersion && old.ApprovalContainer == b.ApprovalContainer && old.Rejected == b.Rejected && old.ApprovalRequest == b.ApprovalRequest {
				delete(wanted, id)
				continue
			}
			if err := tx.DeleteApproval(ctx, id); err != nil {
				return err
			}
			if err := tx.BumpNodes(ctx, old.Node); err != nil {
				return err
			}
			agentsChanged = true
		}
		for _, b := range wanted {
			if err := tx.InsertApproval(ctx, b); err != nil {
				return err
			}
			if err := tx.BumpNodes(ctx, b.Node); err != nil {
				return err
			}
			agentsChanged = true
		}
		for _, route := range current {
			for _, drain := range route.Draining {
				started, err := tx.StartDrain(ctx, drain.Placement, now)
				if err != nil {
					return err
				}
				if now.Sub(started) < routeDrainDelay {
					continue
				}
				removed, err := tx.RemoveDrained(ctx, drain.Placement)
				if err != nil {
					return err
				}
				placementsRemoved = placementsRemoved || removed
				if err := tx.BumpNodes(ctx, drain.Node); err != nil {
					return err
				}
				agentsChanged = true
			}
			if route.Deleting {
				if err := tx.DeleteAppWithoutPlacements(ctx, route.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if placementsRemoved {
		s.signals.NotifyScheduler()
	}
	if agentsChanged {
		s.signals.NotifyAgents()
	}
	return nil
}
