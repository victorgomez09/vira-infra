package rpc

import (
	"context"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func builderCredentials(agent *pb.BuildAgent) *services.BuilderCredentials {
	if agent == nil {
		return nil
	}
	return &services.BuilderCredentials{
		NodeID: agent.NodeId, Token: agent.Token, Arch: agent.Arch, Registry: agent.Registry,
		SourceSelection: agent.SourceSelection,
	}
}

func (s *Server) PollBuild(ctx context.Context, req *pb.PollBuildRequest) (*pb.BuildAssignment, error) {
	assignment, err := s.Builds.Poll(ctx, builderCredentials(req.GetAgent()))
	if err != nil {
		return nil, storageError("build", err)
	}
	if assignment == nil {
		return &pb.BuildAssignment{}, nil
	}
	return &pb.BuildAssignment{
		Id: assignment.ID, Lease: assignment.Lease, Repository: assignment.Repository, Revision: assignment.Revision,
		Branch: assignment.Branch, Path: assignment.Path, Image: assignment.Image,
	}, nil
}

func (s *Server) RenewBuild(ctx context.Context, req *pb.BuildLeaseRequest) (*pb.BuildAck, error) {
	if err := s.Builds.Renew(ctx, builderCredentials(req.GetAgent()), req.Id, req.Lease); err != nil {
		return nil, storageError("build", err)
	}
	return &pb.BuildAck{}, nil
}

func (s *Server) FinishBuild(ctx context.Context, req *pb.FinishBuildRequest) (*pb.BuildAck, error) {
	assignment := req.GetAssignment()
	if assignment == nil {
		return nil, status.Error(codes.InvalidArgument, "missing build assignment")
	}
	if err := s.Builds.Finish(ctx, builderCredentials(assignment.GetAgent()), assignment.Id, assignment.Lease, req.Error); err != nil {
		return nil, storageError("build", err)
	}
	return &pb.BuildAck{}, nil
}
