package services

import (
	"context"
	"errors"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// JobNodeLostAfter is how long a silent node keeps its jobs before they become uncertain.
const JobNodeLostAfter = time.Minute

type JobAgentRepository interface {
	JobNodeConnected(ctx context.Context, nodeID string, since time.Time) (bool, error)
	// NodeJob returns the run the node must act on next, or "" when it has none.
	NodeJob(ctx context.Context, nodeID string) (string, error)
	GetJob(context.Context, string) (models.JobRun, error)
	JobSecrets(context.Context, string) ([]models.EncryptedSecret, error)
	// NodeLastSeen reports false when the node is unknown.
	NodeLastSeen(ctx context.Context, nodeID string) (time.Time, bool, error)
	MarkNodeJobsUncertain(ctx context.Context, nodeID string, now time.Time) (int64, error)
	StartJob(ctx context.Context, id, nodeID string, now time.Time) error
	FinishJob(ctx context.Context, id, nodeID string, exitCode int, now time.Time) error
	MarkJobUncertain(ctx context.Context, id, nodeID string, now time.Time) error
	AcknowledgeJobCleanup(ctx context.Context, id, nodeID string) error
}

type AgentCredentials struct {
	NodeID, Token string
}

type JobAssignment struct {
	Run          models.JobRun
	SecretFiles  []*pb.SecretFile
	StorageOwner string
}

type JobAgents struct {
	repo      JobAgentRepository
	secrets   SecretService
	joinToken [32]byte
	settings  *Settings
}

func NewJobAgents(repo JobAgentRepository, secrets SecretService, joinToken [32]byte, settings *Settings) JobAgents {
	return JobAgents{repo: repo, secrets: secrets, joinToken: joinToken, settings: settings}
}

func (s JobAgents) authorize(agent *AgentCredentials) error {
	if agent == nil || !s.settings.RequireNodeTokens {
		return models.NewError(models.KindForbidden, "jobs require TLS and an individual node token")
	}
	private, accepted := s.secrets.Authenticate(agent.NodeID, agent.Token, s.joinToken)
	if !private || !accepted {
		return models.NewError(models.KindUnauthenticated, "invalid node token")
	}
	return nil
}

// Poll returns the pending execution or cleanup of the node, or nil when there is none.
func (s JobAgents) Poll(ctx context.Context, agent *AgentCredentials) (*JobAssignment, error) {
	if err := s.authorize(agent); err != nil {
		return nil, err
	}
	connected, err := s.repo.JobNodeConnected(ctx, agent.NodeID, time.Now().Add(-OfflineAfter))
	if err != nil {
		return nil, err
	}
	if !connected {
		return nil, models.NewError(models.KindPrecondition, "node is not connected or does not support jobs")
	}
	id, err := s.repo.NodeJob(ctx, agent.NodeID)
	if err != nil || id == "" {
		return nil, err
	}
	run, err := s.repo.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.NodeID == nil || *run.NodeID != agent.NodeID ||
		(run.Status != "assigned" && run.Status != "running" &&
			!((run.Status == "succeeded" || run.Status == "failed") && run.Resolution == nil)) {
		return nil, nil
	}
	assignment := &JobAssignment{Run: run, StorageOwner: run.ID}
	if run.AppID != nil {
		assignment.StorageOwner = *run.AppID
	}
	if run.Status == "assigned" || run.Status == "running" {
		encrypted, err := s.repo.JobSecrets(ctx, id)
		if err != nil {
			return nil, err
		}
		assignment.SecretFiles, err = s.secrets.Open(run.SecretOwner, encrypted)
		if err != nil {
			return nil, err
		}
	}
	return assignment, nil
}

func (s JobAgents) Report(ctx context.Context, agent *AgentCredentials, id, state string, exitCode int) error {
	if err := s.authorize(agent); err != nil {
		return err
	}
	if id == "" || (state != "running" && state != "finished" && state != "uncertain" && state != "cleaned") {
		return models.NewError(models.KindInvalid, "invalid job report")
	}
	now := time.Now()
	lastSeen, known, err := s.repo.NodeLastSeen(ctx, agent.NodeID)
	if err != nil {
		return err
	}
	if !known {
		return models.NewError(models.KindPrecondition, "unknown node")
	}
	if lastSeen.Before(now.Add(-JobNodeLostAfter)) {
		if _, err := s.repo.MarkNodeJobsUncertain(ctx, agent.NodeID, now); err != nil {
			return err
		}
	}
	switch state {
	case "running":
		err = s.repo.StartJob(ctx, id, agent.NodeID, now)
	case "finished":
		err = s.repo.FinishJob(ctx, id, agent.NodeID, exitCode, now)
	case "uncertain":
		err = s.repo.MarkJobUncertain(ctx, id, agent.NodeID, now)
	case "cleaned":
		err = s.repo.AcknowledgeJobCleanup(ctx, id, agent.NodeID)
	}
	if errors.Is(err, models.ErrJobTransition) {
		return models.NewError(models.KindPrecondition, "job is no longer assigned to this node")
	}
	return err
}
