package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
	"uuid"

	"github.com/distribution/reference"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

type DeploymentTx interface {
	Target(ctx context.Context, appID string) (models.DeploymentTarget, error)
	HasActive(ctx context.Context, appID string) (bool, error)
	HasReplicaWithoutImagePull(ctx context.Context, appID string) (bool, error)
	// LatestBuiltImage returns "" when the image has never been built for the app.
	LatestBuiltImage(ctx context.Context, appID, image string) (string, error)
	Insert(context.Context, models.NewDeployment) error
}

type DeploymentRepository interface {
	DeploymentTransaction(context.Context, func(DeploymentTx) error) error
	Deployment(ctx context.Context, id string) (models.Deployment, error)
	Deployments(ctx context.Context, appID string, limit, offset int) ([]models.Deployment, error)
	RequeueExpiredBuilds(context.Context, time.Time) error
	NextPublished(context.Context) (*models.PublishedDeployment, error)
	FailPublished(ctx context.Context, id, reason string) error
}

type Deployments struct {
	repo     DeploymentRepository
	apps     Apps
	settings *Settings
	wake     chan struct{}
}

func NewDeployments(repo DeploymentRepository, apps Apps, settings *Settings) *Deployments {
	return &Deployments{repo: repo, apps: apps, settings: settings, wake: make(chan struct{}, 1)}
}

// Request queues a rollout of the stored application configuration, building it first when needed.
func (s *Deployments) Request(ctx context.Context, appID string, build bool) (models.Deployment, error) {
	var deployment models.Deployment
	err := s.repo.DeploymentTransaction(ctx, func(tx DeploymentTx) error {
		record, err := s.plan(ctx, tx, appID, build)
		if err != nil {
			return err
		}
		if err := tx.Insert(ctx, record); err != nil {
			return err
		}
		deployment = models.Deployment{ID: record.ID, AppID: appID, Status: record.Status}
		return nil
	})
	if err != nil {
		return models.Deployment{}, err
	}
	if deployment.Status == "published" {
		s.Notify()
	}
	return deployment, nil
}

func (s *Deployments) plan(ctx context.Context, tx DeploymentTx, appID string, build bool) (models.NewDeployment, error) {
	var none models.NewDeployment
	target, err := tx.Target(ctx, appID)
	if err != nil {
		return none, err
	}
	if target.Deleting {
		return none, models.NewError(models.KindConflict, "application is being deleted")
	}
	active, err := tx.HasActive(ctx, appID)
	if err != nil {
		return none, err
	}
	if active {
		return none, models.ErrDeploymentActive
	}
	app := target.Config
	if len(app.MigrationCommand) != 0 && !s.settings.RequireNodeTokens {
		return none, models.NewError(models.KindUnavailable, "migrations require gRPC TLS and individual node tokens")
	}
	if !target.Automatic {
		unsupported, err := tx.HasReplicaWithoutImagePull(ctx, appID)
		if err != nil {
			return none, err
		}
		if unsupported {
			return none, models.NewError(models.KindConflict, "all assigned agents must support image refresh")
		}
	}
	record := models.NewDeployment{
		AppID: appID, Slug: app.Slug, Arch: app.TargetArch, ExpectedVersion: target.Version,
		Status: "published", Image: app.Image, Artifact: app.Image,
	}
	if !build && app.Build != nil {
		latest, err := tx.LatestBuiltImage(ctx, appID, app.Build.Image)
		if err != nil {
			return none, err
		}
		if latest != "" {
			record.Image, record.Artifact = latest, latest
		} else {
			build = true
		}
	}
	if build {
		if !s.settings.RequireNodeTokens {
			return none, models.NewError(models.KindUnavailable, "builds require gRPC TLS and individual node tokens")
		}
		if app.Build == nil || !ValidAppBuild(app.Build) || (app.TargetArch != "amd64" && app.TargetArch != "arm64") {
			return none, models.NewError(models.KindInvalid, "application requires build configuration and target_arch")
		}
		record.Manifest.Source = *app.Build
		named, err := reference.ParseNormalizedNamed(app.Build.Image)
		if err != nil {
			return none, err
		}
		record.Status, record.Image, record.Registry, record.Artifact = "queued", app.Build.Image, reference.Domain(named), ""
	} else if record.Image == "" {
		return none, models.NewError(models.KindConflict, "application has no image to deploy")
	}
	record.ID, record.Build, record.CreatedAt = uuid.New().String(), build, time.Now()
	return record, nil
}

func (s *Deployments) Get(ctx context.Context, id string) (models.Deployment, error) {
	return s.repo.Deployment(ctx, id)
}

func (s *Deployments) List(ctx context.Context, appID string, limit, offset int) ([]models.Deployment, error) {
	if !validation.Identifier.MatchString(appID) {
		return nil, models.NewError(models.KindInvalid, "app_id is required")
	}
	return s.repo.Deployments(ctx, appID, limit, offset)
}

// Notify wakes Run after a deployment becomes ready to apply.
func (s *Deployments) Notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Deployments) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := s.repo.RequeueExpiredBuilds(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("requeue expired builds: %v", err)
		}
		if err := s.ApplyPublished(ctx); err != nil && ctx.Err() == nil {
			log.Printf("apply deployment: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		}
	}
}

// ApplyPublished applies the oldest published deployment to its application.
func (s *Deployments) ApplyPublished(ctx context.Context) error {
	next, err := s.repo.NextPublished(ctx)
	if err != nil || next == nil {
		return err
	}
	if next.AppID == nil || next.ExpectedVersion == nil {
		err = errors.New("deployment is not associated with an existing application")
	} else {
		_, err = s.apps.ApplyDeployment(ctx, *next.AppID, *next.ExpectedVersion, next.Artifact, next.ID)
	}
	if err != nil {
		log.Printf("deployment %s failed: %v", next.ID, err)
		return s.repo.FailPublished(ctx, next.ID, fmt.Sprintf("could not apply application: %v", err))
	}
	return nil
}
