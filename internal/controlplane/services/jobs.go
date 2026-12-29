package services

import (
	"math"
	"strings"

	"github.com/robfig/cron/v3"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func ParseCron(expression string) (cron.Schedule, error) {
	return cronParser.Parse(expression)
}

func ValidJobSpec(spec models.JobSpec) bool {
	return validJobSpec(spec, true)
}

func validJobSpec(spec models.JobSpec, requireImage bool) bool {
	if (requireImage && strings.TrimSpace(spec.Image) == "") || strings.ContainsAny(spec.Image, "\x00\r\n") ||
		len(spec.Command) == 0 || len(spec.Command) > 128 || strings.TrimSpace(spec.Command[0]) == "" ||
		spec.CPUMillicores == 0 || spec.CPUMillicores > math.MaxInt64/1_000_000 ||
		spec.MemoryBytes == 0 || spec.MemoryBytes > math.MaxInt64 ||
		(spec.TargetArch != "" && spec.TargetArch != "amd64" && spec.TargetArch != "arm64") ||
		len(spec.Volumes) > 32 {
		return false
	}
	for _, arg := range spec.Command {
		if len(arg) > 8192 || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	for key, value := range spec.EnvVars {
		if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
			return false
		}
	}
	names, paths := make(map[string]bool), make(map[string]bool)
	for _, volume := range spec.Volumes {
		if !validation.Identifier.MatchString(volume.Name) || names[volume.Name] ||
			!validVolumeMountPath(volume.ContainerPath) || paths[volume.ContainerPath] {
			return false
		}
		names[volume.Name], paths[volume.ContainerPath] = true, true
	}
	return true
}

func ValidJobSecretMounts(volumes []models.AppVolume, secrets []models.SecretInput) bool {
	for _, volume := range volumes {
		for _, secret := range secrets {
			if volume.ContainerPath == secret.MountPath {
				return false
			}
		}
	}
	return true
}
