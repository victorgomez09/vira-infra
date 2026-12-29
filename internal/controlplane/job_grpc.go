package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Server) authorizeJobAgent(agent *pb.JobAgent) error {
	if agent == nil || !s.requireNodeTokens {
		return status.Error(codes.PermissionDenied, "jobs require TLS and an individual node token")
	}
	private, accepted := s.secrets.Authenticate(agent.NodeId, agent.Token, s.joinToken)
	if !private || !accepted {
		return status.Error(codes.Unauthenticated, "invalid node token")
	}
	return nil
}

func jobStorageError(err error) error {
	log.Printf("job storage: %v", err)
	return status.Error(codes.Internal, "job storage unavailable")
}

func (s *Server) PollJob(ctx context.Context, req *pb.PollJobRequest) (*pb.JobAssignment, error) {
	agent := req.GetAgent()
	if err := s.authorizeJobAgent(agent); err != nil {
		return nil, err
	}
	var connected bool
	if err := s.store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes
		WHERE node_id=? AND jobs=1 AND last_heartbeat>=?)`, agent.NodeId, time.Now().Add(-offlineAfter).UnixMilli()).Scan(&connected); err != nil {
		return nil, jobStorageError(err)
	}
	if !connected {
		return nil, status.Error(codes.FailedPrecondition, "node is not connected or does not support jobs")
	}
	var id string
	err := s.store.db.QueryRowContext(ctx, `SELECT run_id FROM job_runs WHERE node_id=?
		AND (status IN ('assigned','running') OR
			(status IN ('succeeded','failed') AND resolution IS NULL AND cleanup_ack=0))
		ORDER BY CASE WHEN status IN ('succeeded','failed') THEN 0 ELSE 1 END,created_at,run_id LIMIT 1`, agent.NodeId).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return &pb.JobAssignment{}, nil
	}
	if err != nil {
		return nil, jobStorageError(err)
	}
	run, err := s.store.GetJob(ctx, id)
	if err != nil {
		return nil, jobStorageError(err)
	}
	if run.NodeID == nil || *run.NodeID != agent.NodeId ||
		(run.Status != "assigned" && run.Status != "running" &&
			!((run.Status == "succeeded" || run.Status == "failed") && run.Resolution == nil)) {
		return &pb.JobAssignment{}, nil
	}
	var files []*pb.SecretFile
	if run.Status == "assigned" || run.Status == "running" {
		encrypted, err := s.store.JobSecrets(ctx, id)
		if err != nil {
			return nil, jobStorageError(err)
		}
		files, err = s.secrets.Open(run.SecretOwner, encrypted)
		if err != nil {
			return nil, jobStorageError(err)
		}
	}
	owner := run.ID
	if run.AppID != nil {
		owner = *run.AppID
	}
	assignment := &pb.JobAssignment{
		Id: run.ID, Image: run.Spec.Image, Command: run.Spec.Command, EnvVars: run.Spec.EnvVars,
		CpuMillicores: run.Spec.CPUMillicores, MemoryBytes: run.Spec.MemoryBytes,
		SecretFiles: files, StorageOwner: owner, State: run.Status,
		PullImage: run.Spec.PullImage,
	}
	if run.ExitCode != nil {
		assignment.ExitCode = int32(*run.ExitCode)
	}
	for _, volume := range run.Spec.Volumes {
		assignment.Volumes = append(assignment.Volumes, &pb.VolumeMount{
			VolumeName: volume.Name, ContainerPath: volume.ContainerPath, ReadOnly: volume.ReadOnly,
		})
	}
	return assignment, nil
}

func (s *Server) ReportJob(ctx context.Context, req *pb.ReportJobRequest) (*pb.JobAck, error) {
	agent := req.GetAgent()
	if err := s.authorizeJobAgent(agent); err != nil {
		return nil, err
	}
	if req.Id == "" || (req.State != "running" && req.State != "finished" && req.State != "uncertain" && req.State != "cleaned") {
		return nil, status.Error(codes.InvalidArgument, "invalid job report")
	}
	now := time.Now()
	var lastSeen int64
	err := s.store.db.QueryRowContext(ctx, `SELECT last_heartbeat FROM nodes WHERE node_id=?`, agent.NodeId).Scan(&lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, status.Error(codes.FailedPrecondition, "unknown node")
	}
	if err != nil {
		return nil, jobStorageError(err)
	}
	if time.UnixMilli(lastSeen).Before(now.Add(-failoverAfter)) {
		if _, err := s.store.MarkNodeJobsUncertain(ctx, agent.NodeId, now); err != nil {
			return nil, jobStorageError(err)
		}
	}
	switch req.State {
	case "running":
		err = s.store.StartJob(ctx, req.Id, agent.NodeId, now)
	case "finished":
		err = s.store.FinishJob(ctx, req.Id, agent.NodeId, int(req.ExitCode), now)
	case "uncertain":
		err = s.store.MarkJobUncertain(ctx, req.Id, agent.NodeId, now)
	case "cleaned":
		err = s.store.AcknowledgeJobCleanup(ctx, req.Id, agent.NodeId)
	}
	if errors.Is(err, repository.ErrJobTransition) {
		return nil, status.Error(codes.FailedPrecondition, "job is no longer assigned to this node")
	}
	if err != nil {
		return nil, jobStorageError(err)
	}
	return &pb.JobAck{}, nil
}
