package rpc

import (
	"context"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func agentCredentials(agent *pb.JobAgent) *services.AgentCredentials {
	if agent == nil {
		return nil
	}
	return &services.AgentCredentials{NodeID: agent.NodeId, Token: agent.Token}
}

func (s *Server) PollJob(ctx context.Context, req *pb.PollJobRequest) (*pb.JobAssignment, error) {
	assignment, err := s.Jobs.Poll(ctx, agentCredentials(req.GetAgent()))
	if err != nil {
		return nil, storageError("job", err)
	}
	if assignment == nil {
		return &pb.JobAssignment{}, nil
	}
	run := assignment.Run
	response := &pb.JobAssignment{
		Id: run.ID, Image: run.Spec.Image, Command: run.Spec.Command, EnvVars: run.Spec.EnvVars,
		CpuMillicores: run.Spec.CPUMillicores, MemoryBytes: run.Spec.MemoryBytes,
		SecretFiles: assignment.SecretFiles, StorageOwner: assignment.StorageOwner, State: run.Status,
		PullImage: run.Spec.PullImage,
	}
	if run.ExitCode != nil {
		response.ExitCode = int32(*run.ExitCode)
	}
	for _, volume := range run.Spec.Volumes {
		response.Volumes = append(response.Volumes, &pb.VolumeMount{
			VolumeName: volume.Name, ContainerPath: volume.ContainerPath, ReadOnly: volume.ReadOnly,
		})
	}
	return response, nil
}

func (s *Server) ReportJob(ctx context.Context, req *pb.ReportJobRequest) (*pb.JobAck, error) {
	if err := s.Jobs.Report(ctx, agentCredentials(req.GetAgent()), req.Id, req.State, int(req.ExitCode)); err != nil {
		return nil, storageError("job", err)
	}
	return &pb.JobAck{}, nil
}
