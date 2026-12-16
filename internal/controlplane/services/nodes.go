package services

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

const OfflineAfter = 15 * time.Second

var (
	ErrInvalidNode      = errors.New("invalid node identity, hostname or architecture")
	ErrInvalidWireGuard = errors.New("invalid WireGuard IP")
)

type NodeRepository interface {
	Ping(context.Context) error
	Handshake(context.Context, *pb.Handshake, time.Time) error
	Heartbeat(context.Context, string, *pb.Heartbeat, time.Time) error
	Nodes(context.Context) ([]models.Node, error)
}

type Nodes struct {
	repo NodeRepository
	now  func() time.Time
}

func NewNodes(repo NodeRepository, now func() time.Time) Nodes {
	return Nodes{repo: repo, now: now}
}

func (s Nodes) Register(ctx context.Context, h *pb.Handshake) error {
	if _, err := netip.ParseAddr(h.WgIp); err != nil {
		return ErrInvalidWireGuard
	}
	if !validation.Identifier.MatchString(h.NodeId) || strings.TrimSpace(h.Hostname) == "" || len(h.Hostname) > 253 ||
		(h.Arch != "amd64" && h.Arch != "arm64") {
		return ErrInvalidNode
	}
	return s.repo.Handshake(ctx, h, s.now())
}

func (s Nodes) RecordHeartbeat(ctx context.Context, nodeID string, h *pb.Heartbeat) error {
	return s.repo.Heartbeat(ctx, nodeID, h, s.now())
}

func (s Nodes) CheckHealth(ctx context.Context) error {
	return s.repo.Ping(ctx)
}

func (s Nodes) List(ctx context.Context) ([]models.Node, error) {
	nodes, err := s.repo.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().Add(-OfflineAfter)
	for i := range nodes {
		nodes[i].Status = "online"
		if nodes[i].LastHeartbeatAt.Before(cutoff) {
			nodes[i].Status = "offline"
		}
	}
	return nodes, nil
}
