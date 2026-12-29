package services

import (
	"context"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// Sync exchanges node state for desired state on an agent stream.
type Sync struct {
	Nodes      Nodes
	Placements Placements
}

func (s Sync) Connect(ctx context.Context, h *pb.Handshake, private bool) (*pb.DesiredStateUpdate, error) {
	if err := s.Nodes.Register(ctx, h); err != nil {
		return nil, err
	}
	return s.Placements.Desired(ctx, h.NodeId, nil, private)
}

func (s Sync) Heartbeat(ctx context.Context, nodeID string, heartbeat *pb.Heartbeat, revision uint64, private bool) (*pb.DesiredStateUpdate, error) {
	if err := s.Nodes.RecordHeartbeat(ctx, nodeID, heartbeat); err != nil {
		return nil, err
	}
	return s.Placements.Desired(ctx, nodeID, &revision, private)
}
