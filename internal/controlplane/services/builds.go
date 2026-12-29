package services

import (
	"context"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

const buildLeaseDuration = 90 * time.Second

type BuildTx interface {
	NodeConnected(ctx context.Context, nodeID, arch string, since time.Time) (bool, error)
	RequeueExpiredBuilds(context.Context, time.Time) error
	NodeBuilding(ctx context.Context, nodeID string) (bool, error)
	// NextQueued returns nil when there is no compatible build.
	NextQueued(ctx context.Context, registry, arch string, sourceSelection bool) (*models.QueuedBuild, error)
	StartBuild(ctx context.Context, id, nodeID, lease, artifact string, until time.Time) error
}

type BuildRepository interface {
	BuildTransaction(context.Context, func(BuildTx) error) error
	RenewLease(ctx context.Context, id, nodeID, lease string, now, until time.Time) (bool, error)
	FinishLease(ctx context.Context, id, nodeID, lease, state, failure string, now time.Time) (bool, error)
	// LeaseStatus returns "" when the node never held the lease.
	LeaseStatus(ctx context.Context, id, nodeID, lease string) (string, error)
}

type BuilderCredentials struct {
	NodeID, Token, Arch, Registry string
	SourceSelection               bool
}

type BuildAssignment struct {
	ID, Lease, Repository, Revision, Branch, Path, Image string
}

type Builds struct {
	repo        BuildRepository
	deployments *Deployments
	secrets     SecretService
	joinToken   [32]byte
	settings    *Settings
}

func NewBuilds(repo BuildRepository, deployments *Deployments, secrets SecretService, joinToken [32]byte, settings *Settings) Builds {
	return Builds{repo: repo, deployments: deployments, secrets: secrets, joinToken: joinToken, settings: settings}
}

func (s Builds) authorize(agent *BuilderCredentials) error {
	if agent == nil || !s.settings.RequireNodeTokens {
		return models.NewError(models.KindForbidden, "builds require TLS and an individual node token")
	}
	private, accepted := s.secrets.Authenticate(agent.NodeID, agent.Token, s.joinToken)
	if !accepted || !private {
		return models.NewError(models.KindUnauthenticated, "invalid node token")
	}
	if agent.Arch != "amd64" && agent.Arch != "arm64" || agent.Registry == "" {
		return models.NewError(models.KindInvalid, "invalid builder capabilities")
	}
	return nil
}

// Poll leases one build to the node; a nil assignment means there is no work.
func (s Builds) Poll(ctx context.Context, agent *BuilderCredentials) (*BuildAssignment, error) {
	if err := s.authorize(agent); err != nil {
		return nil, err
	}
	var assignment *BuildAssignment
	err := s.repo.BuildTransaction(ctx, func(tx BuildTx) error {
		now := time.Now()
		connected, err := tx.NodeConnected(ctx, agent.NodeID, agent.Arch, now.Add(-OfflineAfter))
		if err != nil {
			return err
		}
		if !connected {
			return models.NewError(models.KindPrecondition, "node is not connected")
		}
		if err := tx.RequeueExpiredBuilds(ctx, now); err != nil {
			return err
		}
		busy, err := tx.NodeBuilding(ctx, agent.NodeID)
		if err != nil || busy {
			return err
		}
		queued, err := tx.NextQueued(ctx, agent.Registry, agent.Arch, agent.SourceSelection)
		if err != nil || queued == nil {
			return err
		}
		lease := uuid.New().String()
		assignment = &BuildAssignment{
			ID: queued.ID, Lease: lease, Repository: queued.Repository, Revision: queued.Revision,
			Branch: queued.Manifest.Source.Branch, Path: queued.Manifest.Source.Path,
			Image: queued.Image + ":vira-" + queued.ID + "-" + lease,
		}
		return tx.StartBuild(ctx, queued.ID, agent.NodeID, lease, assignment.Image, now.Add(buildLeaseDuration))
	})
	if err != nil {
		return nil, err
	}
	return assignment, nil
}

func (s Builds) Renew(ctx context.Context, agent *BuilderCredentials, id, lease string) error {
	if err := s.authorize(agent); err != nil {
		return err
	}
	now := time.Now()
	renewed, err := s.repo.RenewLease(ctx, id, agent.NodeID, lease, now, now.Add(buildLeaseDuration))
	if err != nil {
		return err
	}
	if !renewed {
		return models.NewError(models.KindPrecondition, "build lease expired")
	}
	return nil
}

// Finish records the build result and accepts identical repeated reports.
func (s Builds) Finish(ctx context.Context, agent *BuilderCredentials, id, lease, failure string) error {
	if err := s.authorize(agent); err != nil {
		return err
	}
	if len(failure) > 1024 {
		return models.NewError(models.KindInvalid, "build error is too long")
	}
	state := "published"
	if failure != "" {
		state = "failed"
	}
	finished, err := s.repo.FinishLease(ctx, id, agent.NodeID, lease, state, failure, time.Now())
	if err != nil {
		return err
	}
	if !finished {
		current, err := s.repo.LeaseStatus(ctx, id, agent.NodeID, lease)
		if err != nil {
			return err
		}
		if current == "" || (current != state && !(state == "published" && current == "succeeded")) {
			return models.NewError(models.KindPrecondition, "build lease expired")
		}
	}
	if state == "published" {
		s.deployments.Notify()
	}
	return nil
}
