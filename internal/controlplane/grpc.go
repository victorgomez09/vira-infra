package controlplane

import (
	"errors"
	"io"
	"log"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Server) StreamSync(stream pb.ClusterControl_StreamSyncServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	h := first.GetHandshake()
	if h == nil {
		return status.Error(codes.InvalidArgument, "first message must be a handshake")
	}
	private, accepted := s.secrets.Authenticate(h.NodeId, h.JoinToken, s.joinToken)
	if !accepted || (s.requireNodeTokens && !private) {
		return status.Error(codes.Unauthenticated, "invalid join token")
	}

	ctx := stream.Context()
	if s.mesh != nil {
		matches, err := s.mesh.matchesNode(ctx, h.NodeId, h.WgIp)
		if err != nil {
			return syncError(h.NodeId, err)
		}
		if !matches {
			return status.Error(codes.FailedPrecondition, "node has not registered its assigned mesh IP")
		}
	}
	changes, stopWatching := s.store.watchChanges()
	defer stopWatching()
	update, err := s.state.connect(ctx, h, private)
	if err != nil {
		return syncError(h.NodeId, err)
	}
	if err := sendDesired(stream, update); err != nil {
		return err
	}
	revision := update.Revision
	type received struct {
		message *pb.AgentToControl
		err     error
	}
	incoming := make(chan received, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			select {
			case incoming <- received{message: msg, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		var update *pb.DesiredStateUpdate
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changes:
			update, err = s.state.placements.Desired(ctx, h.NodeId, &revision, private)
			if err != nil {
				return syncError(h.NodeId, err)
			}
			if update == nil {
				continue
			}
		case result := <-incoming:
			if errors.Is(result.err, io.EOF) {
				return nil
			}
			if result.err != nil {
				return result.err
			}
			heartbeat := result.message.GetHeartbeat()
			if heartbeat == nil {
				return status.Error(codes.InvalidArgument, "expected a heartbeat")
			}
			update, err = s.state.syncHeartbeat(ctx, h.NodeId, heartbeat, revision, private)
			if err != nil {
				return syncError(h.NodeId, err)
			}
			if update == nil {
				if h.SelfFencing {
					if err := stream.Send(&pb.ControlToAgent{Payload: &pb.ControlToAgent_HeartbeatAck{
						HeartbeatAck: &pb.HeartbeatAck{},
					}}); err != nil {
						return err
					}
				}
				continue
			}
		}
		if err := sendDesired(stream, update); err != nil {
			return err
		}
		revision = update.Revision
	}
}

func sendDesired(stream pb.ClusterControl_StreamSyncServer, update *pb.DesiredStateUpdate) error {
	return stream.Send(&pb.ControlToAgent{Payload: &pb.ControlToAgent_DesiredState{DesiredState: update}})
}

func syncError(nodeID string, err error) error {
	switch {
	case errors.Is(err, services.ErrInvalidNode), errors.Is(err, services.ErrInvalidWireGuard):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, errSecretNode), errors.Is(err, errRouteNode):
		return status.Error(codes.PermissionDenied, err.Error())
	default:
		log.Printf("sync node %q: %v", nodeID, err)
		return status.Error(codes.Internal, "node state could not be synchronized")
	}
}
