package rpc

import (
	"context"
	"net"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

func (s *Server) RefreshMesh(ctx context.Context, req *pb.MeshRegistration) (*pb.MeshState, error) {
	if s.Mesh == nil {
		return nil, status.Error(codes.FailedPrecondition, "managed mesh is disabled")
	}
	peerHost := ""
	if p, ok := peer.FromContext(ctx); ok {
		if host, _, err := net.SplitHostPort(p.Addr.String()); err == nil {
			peerHost = host
		}
	}
	state, err := s.Mesh.Register(ctx, services.MeshNode{
		NodeID: req.GetNodeId(), Token: req.GetToken(), PublicKey: req.GetPublicKey(),
		ListenPort: req.GetListenPort(), EndpointIP: req.GetEndpointIp(),
	}, peerHost)
	if err != nil {
		if converted, ok := ruleStatus(err); ok {
			return nil, converted
		}
		return nil, status.Error(codes.Internal, err.Error())
	}
	return state, nil
}
