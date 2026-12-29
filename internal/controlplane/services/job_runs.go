package services

import (
	"context"
	"errors"
	"strings"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

type JobRunRepository interface {
	EnqueueJob(context.Context, models.JobRun, []models.EncryptedSecret, time.Time) error
	GetJob(context.Context, string) (models.JobRun, error)
	ResolveJob(ctx context.Context, id string, exitCode int, explanation string, now time.Time) error
	ListJobRuns(ctx context.Context, cronID string, limit, offset int) ([]models.JobRun, error)
	CreateCron(context.Context, models.CronJob, []models.EncryptedSecret) error
	GetCron(context.Context, string) (models.CronJob, error)
	ListCron(ctx context.Context, limit, offset int) ([]models.CronJob, error)
	DeleteCron(context.Context, string) error
}

// JobRequest describes a standalone job; Schedule is only used by cron jobs.
type JobRequest struct {
	models.JobSpec
	Secrets []models.SecretInput `json:"secrets"`
}

type JobRuns struct {
	repo     JobRunRepository
	secrets  SecretService
	settings *Settings
}

func NewJobRuns(repo JobRunRepository, secrets SecretService, settings *Settings) JobRuns {
	return JobRuns{repo: repo, secrets: secrets, settings: settings}
}

// CheckJobs and CheckCron let transports reject requests before reading their body.
func (s JobRuns) CheckJobs() error {
	if !s.settings.RequireNodeTokens {
		return models.NewError(models.KindUnavailable, "jobs require gRPC TLS and individual node tokens")
	}
	return nil
}

func (s JobRuns) CheckCron() error {
	if !s.settings.RequireNodeTokens {
		return models.NewError(models.KindUnavailable, "cron jobs require gRPC TLS and individual node tokens")
	}
	return nil
}

func (s JobRuns) Enqueue(ctx context.Context, request JobRequest) (string, error) {
	if err := s.CheckJobs(); err != nil {
		return "", err
	}
	if !ValidJobSpec(request.JobSpec) || !ValidJobSecretMounts(request.Volumes, request.Secrets) {
		return "", models.NewError(models.KindInvalid, "invalid job specification")
	}
	id := uuid.New().String()
	owner := "job:" + id
	sealed, err := s.secrets.Seal(owner, request.Secrets)
	if err != nil {
		return "", err
	}
	run := models.JobRun{ID: id, Kind: "job", SecretOwner: owner, Spec: request.JobSpec}
	return id, s.repo.EnqueueJob(ctx, run, sealed, time.Now())
}

func (s JobRuns) Get(ctx context.Context, id string) (models.JobRun, error) {
	return s.repo.GetJob(ctx, id)
}

func (s JobRuns) List(ctx context.Context, cronID string, limit, offset int) ([]models.JobRun, error) {
	return s.repo.ListJobRuns(ctx, cronID, limit, offset)
}

func (s JobRuns) Resolve(ctx context.Context, id string, exitCode int, explanation string) (models.JobRun, error) {
	if _, err := s.repo.GetJob(ctx, id); err != nil {
		return models.JobRun{}, err
	}
	if err := s.repo.ResolveJob(ctx, id, exitCode, explanation, time.Now()); err != nil {
		if errors.Is(err, models.ErrJobTransition) {
			return models.JobRun{}, models.NewError(models.KindConflict, "only an uncertain run or a failed migration confirmed successful can be resolved")
		}
		return models.JobRun{}, err
	}
	return s.repo.GetJob(ctx, id)
}

// ValidResolution reports whether an operator explanation can close a run.
func ValidResolution(explanation string) bool {
	return strings.TrimSpace(explanation) != "" && len(explanation) <= 1024
}

func (s JobRuns) CreateCron(ctx context.Context, expression string, request JobRequest) (models.CronJob, error) {
	if err := s.CheckCron(); err != nil {
		return models.CronJob{}, err
	}
	schedule, err := ParseCron(expression)
	now := time.Now().UTC()
	if err != nil || !ValidJobSpec(request.JobSpec) || !ValidJobSecretMounts(request.Volumes, request.Secrets) {
		return models.CronJob{}, models.NewError(models.KindInvalid, "invalid cron schedule or job specification")
	}
	next := schedule.Next(now)
	if next.IsZero() {
		return models.CronJob{}, models.NewError(models.KindInvalid, "cron schedule has no future occurrence")
	}
	id := uuid.New().String()
	sealed, err := s.secrets.Seal("cron:"+id, request.Secrets)
	if err != nil {
		return models.CronJob{}, err
	}
	job := models.CronJob{ID: id, Schedule: expression, Spec: request.JobSpec, NextAt: next, CreatedAt: now}
	if err := s.repo.CreateCron(ctx, job, sealed); err != nil {
		return models.CronJob{}, err
	}
	return s.repo.GetCron(ctx, id)
}

func (s JobRuns) Cron(ctx context.Context, id string) (models.CronJob, error) {
	return s.repo.GetCron(ctx, id)
}

func (s JobRuns) ListCron(ctx context.Context, limit, offset int) ([]models.CronJob, error) {
	return s.repo.ListCron(ctx, limit, offset)
}

func (s JobRuns) DeleteCron(ctx context.Context, id string) error {
	return s.repo.DeleteCron(ctx, id)
}
