package controlplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
	"uuid"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const buildLeaseDuration = 90 * time.Second

func buildStorageError(err error) error {
	log.Printf("build storage: %v", err)
	return status.Error(codes.Internal, "build storage unavailable")
}

func (s *Server) authorizeBuilder(agent *pb.BuildAgent) error {
	if agent == nil || !s.requireNodeTokens {
		return status.Error(codes.PermissionDenied, "builds require TLS and an individual node token")
	}
	private, accepted := s.secrets.Authenticate(agent.NodeId, agent.Token, s.joinToken)
	if !accepted || !private {
		return status.Error(codes.Unauthenticated, "invalid node token")
	}
	if agent.Arch != "amd64" && agent.Arch != "arm64" || agent.Registry == "" {
		return status.Error(codes.InvalidArgument, "invalid builder capabilities")
	}
	return nil
}

func (s *Server) PollBuild(ctx context.Context, req *pb.PollBuildRequest) (*pb.BuildAssignment, error) {
	agent := req.GetAgent()
	if err := s.authorizeBuilder(agent); err != nil {
		return nil, err
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, buildStorageError(err)
	}
	defer tx.Rollback()
	now := time.Now()
	var registered bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes
		WHERE node_id=? AND arch=? AND last_heartbeat>=?)`,
		agent.NodeId, agent.Arch, now.Add(-offlineAfter).UnixMilli()).Scan(&registered)
	if err != nil {
		return nil, buildStorageError(err)
	}
	if !registered {
		return nil, status.Error(codes.FailedPrecondition, "node is not connected")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE builds SET status='queued',node_id=NULL,lease=NULL,lease_until=NULL
		WHERE status='building' AND lease_until<?`, now.UnixMilli()); err != nil {
		return nil, buildStorageError(err)
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM builds WHERE status='building' AND node_id=?)`, agent.NodeId).Scan(&busy); err != nil {
		return nil, buildStorageError(err)
	}
	if busy {
		if err := tx.Commit(); err != nil {
			return nil, buildStorageError(err)
		}
		return &pb.BuildAssignment{}, nil
	}
	assignment := &pb.BuildAssignment{}
	var image string
	var manifestData []byte
	err = tx.QueryRowContext(ctx, `SELECT build_id,repository,revision,image,manifest FROM builds
		WHERE status='queued' AND registry=? AND arch=? AND
		(? OR (revision<>'' AND COALESCE(json_extract(manifest, '$.source.path'),'') IN ('','.')))
		ORDER BY created_at,build_id LIMIT 1`,
		agent.Registry, agent.Arch, agent.SourceSelection).Scan(&assignment.Id, &assignment.Repository, &assignment.Revision, &image, &manifestData)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return nil, buildStorageError(err)
		}
		return &pb.BuildAssignment{}, nil
	}
	if err != nil {
		return nil, buildStorageError(err)
	}
	var manifest deploymentManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, buildStorageError(err)
	}
	assignment.Branch = manifest.Source.Branch
	assignment.Path = manifest.Source.Path
	assignment.Lease = uuid.New().String()
	assignment.Image = image + ":vira-" + assignment.Id + "-" + assignment.Lease
	_, err = tx.ExecContext(ctx, `UPDATE builds SET status='building',node_id=?,lease=?,lease_until=?,artifact=?
		WHERE build_id=? AND status='queued'`, agent.NodeId, assignment.Lease, now.Add(buildLeaseDuration).UnixMilli(), assignment.Image, assignment.Id)
	if err != nil {
		return nil, buildStorageError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, buildStorageError(err)
	}
	return assignment, nil
}

func (s *Server) RenewBuild(ctx context.Context, req *pb.BuildLeaseRequest) (*pb.BuildAck, error) {
	if err := s.authorizeBuilder(req.GetAgent()); err != nil {
		return nil, err
	}
	now := time.Now()
	result, err := s.store.db.ExecContext(ctx, `UPDATE builds SET lease_until=?
		WHERE build_id=? AND node_id=? AND lease=? AND status='building' AND lease_until>=?`,
		now.Add(buildLeaseDuration).UnixMilli(), req.Id, req.Agent.NodeId, req.Lease, now.UnixMilli())
	if err != nil {
		return nil, buildStorageError(err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return nil, buildStorageError(err)
	}
	if rows != 1 {
		return nil, status.Error(codes.FailedPrecondition, "build lease expired")
	}
	return &pb.BuildAck{}, nil
}

func (s *Server) FinishBuild(ctx context.Context, req *pb.FinishBuildRequest) (*pb.BuildAck, error) {
	assignment := req.GetAssignment()
	if assignment == nil {
		return nil, status.Error(codes.InvalidArgument, "missing build assignment")
	}
	if err := s.authorizeBuilder(assignment.GetAgent()); err != nil {
		return nil, err
	}
	if len(req.Error) > 1024 {
		return nil, status.Error(codes.InvalidArgument, "build error is too long")
	}
	state := "published"
	if req.Error != "" {
		state = "failed"
	}
	result, err := s.store.db.ExecContext(ctx, `UPDATE builds SET status=?,error=?,
		published_at=CASE WHEN ?='published' THEN ? ELSE NULL END
		WHERE build_id=? AND node_id=? AND lease=? AND status='building' AND lease_until>=?`,
		state, req.Error, state, time.Now().UnixMilli(), assignment.Id, assignment.Agent.NodeId, assignment.Lease, time.Now().UnixMilli())
	if err != nil {
		return nil, buildStorageError(err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return nil, buildStorageError(err)
	}
	if rows == 0 {
		var current string
		err := s.store.db.QueryRowContext(ctx, `SELECT status FROM builds WHERE build_id=? AND node_id=? AND lease=?`,
			assignment.Id, assignment.Agent.NodeId, assignment.Lease).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, buildStorageError(err)
		}
		if errors.Is(err, sql.ErrNoRows) || (current != state && !(state == "published" && current == "succeeded")) {
			return nil, status.Error(codes.FailedPrecondition, "build lease expired")
		}
	}
	if state == "published" {
		s.notifyDeployments()
	}
	return &pb.BuildAck{}, nil
}
