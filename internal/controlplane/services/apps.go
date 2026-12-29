package services

import (
	"context"
	"math"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"
	"uuid"

	"github.com/distribution/reference"
	"github.com/victorgomez09/vira-infra/internal/buildsource"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var internalServiceName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func ValidInternalName(name string) bool { return internalServiceName.MatchString(name) }

func ValidAppBuild(build *models.AppBuild) bool {
	if build == nil {
		return true
	}
	u, err := url.Parse(build.Repository)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Port() != "" ||
		strings.ContainsAny(build.Repository, "\r\n\x00") ||
		buildsource.Validate(build.Revision, build.Branch, build.Path) != nil {
		return false
	}
	named, err := reference.ParseNormalizedNamed(build.Image)
	return err == nil && reference.Domain(named) != "docker.io" && build.Image == named.Name()
}

func ValidTransport(protocol string, servicePort, healthPort, publicPort uint32, domain string) bool {
	return (protocol == "" || protocol == "tcp" || protocol == "udp") &&
		servicePort > 0 && servicePort <= 65535 && healthPort <= 65535 && publicPort <= 65535 &&
		(protocol != "udp" || healthPort != 0) &&
		(domain == "" || (protocol != "udp" && publicPort == 0))
}

type AppInput struct {
	models.AppConfig
	ReplicaCount  *int                       `json:"replica_count"`
	Replicas      *[]models.Placement        `json:"replicas"`
	Secrets       *[]models.SecretInput      `json:"secrets"`
	SecretChanges *models.SecretChangesInput `json:"secret_changes"`
	Autoscaling   *models.Autoscaling        `json:"autoscaling"`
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
	return s.save(ctx, uuid.New().String(), input, true, nil, "")
}

func (s Apps) Update(ctx context.Context, id string, input AppInput) (models.App, error) {
	if !validation.Identifier.MatchString(id) {
		return models.App{}, models.ErrAppNotFound
	}
	return s.save(ctx, id, input, false, nil, "")
}

func (s Apps) UpdateIfVersion(ctx context.Context, id string, input AppInput, version uint32) (models.App, error) {
	if !validation.Identifier.MatchString(id) {
		return models.App{}, models.ErrAppNotFound
	}
	return s.save(ctx, id, input, false, &version, "")
}

func (s Apps) ApplyDeployment(ctx context.Context, id string, version uint32, image, deploymentID string) (models.App, error) {
	app, err := s.Get(ctx, id)
	if err != nil {
		return models.App{}, err
	}
	config := app.AppConfig
	config.Image = image
	config.PullImage = true
	input := AppInput{AppConfig: config}
	if app.Autoscaling != nil {
		policy := *app.Autoscaling
		policy.DesiredReplicas = 0
		input.Autoscaling = &policy
		if !app.Autoscaling.IsEnabled() {
			input.ReplicaCount = &app.ReplicaCount
		}
	} else {
		input.Replicas = &app.Replicas
	}
	return s.save(ctx, id, input, false, &version, deploymentID)
}

func (s Apps) Delete(ctx context.Context, id string) (bool, error) {
	return s.repo.DeleteApp(ctx, id)
}

func (s Apps) save(ctx context.Context, id string, input AppInput, create bool, expectedVersion *uint32, deploymentID string) (models.App, error) {
	if !validateAppConfig(input.AppConfig) {
		return models.App{}, models.ErrInvalidApp
	}
	replicaCount, err := normalizeScheduling(&input, deploymentID)
	if err != nil {
		return models.App{}, err
	}
	if len(input.MigrationCommand) != 0 && (input.Autoscaling == nil || !validJobSpec(models.JobSpec{
		Image: input.Image, Command: input.MigrationCommand, EnvVars: input.EnvVars, Volumes: input.Volumes,
		CPUMillicores: input.CPUMillicores, MemoryBytes: input.MemoryBytes, TargetArch: input.TargetArch,
	}, false)) {
		return models.App{}, models.ErrInvalidApp
	}
	for key, value := range input.EnvVars {
		if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
			return models.App{}, models.ErrInvalidApp
		}
	}
	volumeNames := make(map[string]bool, len(input.Volumes))
	volumePaths := make(map[string]bool, len(input.Volumes))
	if len(input.Volumes) > 32 {
		return models.App{}, models.ErrInvalidApp
	}
	for _, volume := range input.Volumes {
		if !validation.Identifier.MatchString(volume.Name) || volumeNames[volume.Name] ||
			!validVolumeMountPath(volume.ContainerPath) || volumePaths[volume.ContainerPath] {
			return models.App{}, models.ErrInvalidApp
		}
		volumeNames[volume.Name], volumePaths[volume.ContainerPath] = true, true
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
		App:    models.App{ID: id, AppConfig: input.AppConfig, Replicas: replicas, ReplicaCount: replicaCount, Autoscaling: input.Autoscaling},
		Create: create, ExpectedVersion: expectedVersion, HasNodeToken: protected, DeploymentID: deploymentID,
	}
	if input.Secrets != nil {
		if input.SecretChanges != nil {
			return models.App{}, models.ErrInvalidSecret
		}
		secrets, err := s.secrets.Seal(id, *input.Secrets)
		if err != nil {
			return models.App{}, err
		}
		mutation.Secrets = &secrets
	}
	if input.SecretChanges != nil {
		if create {
			return models.App{}, models.ErrInvalidSecret
		}
		changes := input.SecretChanges
		upsert, err := s.secrets.Seal(id, changes.Upsert)
		if err != nil {
			return models.App{}, err
		}
		seen := make(map[string]bool, len(upsert)+len(changes.Delete))
		for _, secret := range upsert {
			seen[secret.Filename] = true
		}
		for _, name := range changes.Delete {
			if !validation.Identifier.MatchString(name) || seen[name] {
				return models.App{}, models.ErrInvalidSecret
			}
			seen[name] = true
		}
		mutation.SecretChanges = &models.SecretChanges{Upsert: upsert, Delete: changes.Delete}
	}
	return s.repo.SaveApp(ctx, mutation)
}

func validateAppConfig(cfg models.AppConfig) bool {
	return validation.Identifier.MatchString(cfg.Slug) &&
		(strings.TrimSpace(cfg.Image) != "" || cfg.Build != nil) &&
		cfg.InternalPort > 0 && cfg.InternalPort <= 65535 &&
		cfg.CPUMillicores > 0 && cfg.CPUMillicores <= math.MaxInt64/1_000_000 &&
		cfg.MemoryBytes > 0 && cfg.MemoryBytes <= math.MaxInt64 &&
		ValidTransport(cfg.TransportProtocol, cfg.InternalPort, cfg.HealthPort, cfg.PublicPort, cfg.Domain) &&
		(cfg.HealthProtocol == "" || cfg.HealthProtocol == "http" || cfg.HealthProtocol == "tcp") &&
		(cfg.HealthProtocol != "tcp" || cfg.HealthPath == "") &&
		(cfg.InternalName == "" || internalServiceName.MatchString(cfg.InternalName)) &&
		(cfg.HealthPath == "" || (strings.HasPrefix(cfg.HealthPath, "/") && !strings.ContainsAny(cfg.HealthPath, "\x00\r\n"))) &&
		(cfg.TargetArch == "" || cfg.TargetArch == "amd64" || cfg.TargetArch == "arm64") &&
		(cfg.Domain == "" || ValidDomain(cfg.Domain)) &&
		ValidAppBuild(cfg.Build)
}

func normalizeScheduling(input *AppInput, deploymentID string) (int, error) {
	replicaCount := 1
	if input.ReplicaCount != nil {
		replicaCount = *input.ReplicaCount
	}
	if input.Replicas != nil && (input.Autoscaling != nil || input.ReplicaCount != nil) {
		return 0, models.ErrInvalidApp
	}
	if input.Replicas == nil {
		if replicaCount < 0 || (deploymentID == "" && (replicaCount < 1 || replicaCount > 100)) {
			return 0, models.ErrInvalidApp
		}
		if input.Autoscaling == nil || !input.Autoscaling.IsEnabled() {
			if input.Autoscaling != nil && input.Autoscaling.DesiredReplicas != 0 {
				return 0, models.ErrInvalidApp
			}
			enabled := false
			minReplicas, maxReplicas := 1, 5
			if input.Autoscaling != nil {
				if input.Autoscaling.MinReplicas > 0 {
					minReplicas = input.Autoscaling.MinReplicas
				}
				if input.Autoscaling.MaxReplicas > 0 {
					maxReplicas = input.Autoscaling.MaxReplicas
				}
			}
			input.Autoscaling = &models.Autoscaling{Enabled: &enabled, MinReplicas: minReplicas, MaxReplicas: maxReplicas}
		}
	}
	if input.Autoscaling != nil {
		a := input.Autoscaling
		if a.IsEnabled() {
			if a.MinReplicas == 0 {
				a.MinReplicas = 1
			}
			if a.MaxReplicas == 0 {
				a.MaxReplicas = 5
			}
		}
		if a.MinReplicas < 1 || a.MaxReplicas < a.MinReplicas || a.MaxReplicas > 100 ||
			(a.IsEnabled() && (input.ReplicaCount != nil ||
				a.TargetCPUPercent < 1 || a.TargetCPUPercent > 100 ||
				a.TargetMemoryPercent < 1 || a.TargetMemoryPercent > 100)) || a.DesiredReplicas != 0 {
			return 0, models.ErrInvalidApp
		}
	}
	return replicaCount, nil
}

func validVolumeMountPath(value string) bool {
	return strings.HasPrefix(value, "/") && value != "/" && path.Clean(value) == value &&
		!strings.ContainsAny(value, ":\x00\r\n")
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
