package services

import (
	"context"
	"math"
	"net"
	"regexp"
	"strings"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type AppInput struct {
	models.AppConfig
	Replicas    *[]models.Placement   `json:"replicas"`
	Secrets     *[]models.SecretInput `json:"secrets"`
	Autoscaling *models.Autoscaling   `json:"autoscaling"`
}

type AppRepository interface {
	Apps(context.Context, string) ([]models.App, error)
	SaveApp(context.Context, models.AppMutation) (models.App, error)
	DeleteApp(context.Context, string) (bool, error)
}

type Apps struct {
	repo    AppRepository
	secrets SecretService
}

func NewApps(repo AppRepository, secrets SecretService) Apps {
	return Apps{repo: repo, secrets: secrets}
}

func (s Apps) List(ctx context.Context) ([]models.App, error) {
	return s.repo.Apps(ctx, "")
}

func (s Apps) Get(ctx context.Context, id string) (models.App, error) {
	if !validation.Identifier.MatchString(id) {
		return models.App{}, models.ErrAppNotFound
	}
	apps, err := s.repo.Apps(ctx, id)
	if err != nil {
		return models.App{}, err
	}
	if len(apps) == 0 {
		return models.App{}, models.ErrAppNotFound
	}
	return apps[0], nil
}

func (s Apps) Create(ctx context.Context, input AppInput) (models.App, error) {
	return s.save(ctx, uuid.New().String(), input, true)
}

func (s Apps) Update(ctx context.Context, id string, input AppInput) (models.App, error) {
	if !validation.Identifier.MatchString(id) {
		return models.App{}, models.ErrAppNotFound
	}
	return s.save(ctx, id, input, false)
}

func (s Apps) Delete(ctx context.Context, id string) (bool, error) {
	return s.repo.DeleteApp(ctx, id)
}

func (s Apps) save(ctx context.Context, id string, input AppInput, create bool) (models.App, error) {
	if !validation.Identifier.MatchString(input.Slug) || strings.TrimSpace(input.Image) == "" ||
		input.InternalPort == 0 || input.InternalPort > 65535 ||
		input.CPUMillicores == 0 || input.CPUMillicores > math.MaxInt64/1_000_000 ||
		input.MemoryBytes == 0 || input.MemoryBytes > math.MaxInt64 ||
		(input.HealthPath != "" && (!strings.HasPrefix(input.HealthPath, "/") || strings.ContainsAny(input.HealthPath, "\x00\r\n"))) ||
		(input.TargetArch != "" && input.TargetArch != "amd64" && input.TargetArch != "arm64") ||
		(input.Domain != "" && !ValidDomain(input.Domain)) ||
		(input.Autoscaling == nil && input.Replicas == nil) {
		return models.App{}, models.ErrInvalidApp
	}

	if input.Autoscaling != nil {
		a := input.Autoscaling
		if a.MinReplicas < 1 || a.MaxReplicas < a.MinReplicas || a.MaxReplicas > 100 ||
			a.TargetCPUPercent < 1 || a.TargetCPUPercent > 100 ||
			(input.Replicas != nil && len(*input.Replicas) != 0) || a.DesiredReplicas != 0 {
			return models.App{}, models.ErrInvalidApp
		}
	}
	for key, value := range input.EnvVars {
		if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
			return models.App{}, models.ErrInvalidApp
		}
	}
	var replicas []models.Placement
	if input.Replicas != nil {
		replicas = *input.Replicas
	}
	seen := make(map[string]bool, len(replicas))
	protected := make(map[string]bool)
	for _, replica := range replicas {
		if !validation.Identifier.MatchString(replica.ID) || !validation.Identifier.MatchString(replica.NodeID) || seen[replica.ID] {
			return models.App{}, models.ErrInvalidApp
		}
		seen[replica.ID] = true
		protected[replica.NodeID] = s.secrets.HasNodeToken(replica.NodeID)
	}
	mutation := models.AppMutation{
		App:    models.App{ID: id, AppConfig: input.AppConfig, Replicas: replicas, Autoscaling: input.Autoscaling},
		Create: create, HasNodeToken: protected,
	}
	if input.Secrets != nil {
		secrets, err := s.secrets.Seal(id, *input.Secrets)
		if err != nil {
			return models.App{}, err
		}
		mutation.Secrets = &secrets
	}
	return s.repo.SaveApp(ctx, mutation)
}

func ValidDomain(domain string) bool {
	if len(domain) > 253 || strings.ToLower(domain) != domain || !strings.Contains(domain, ".") || net.ParseIP(domain) != nil {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
