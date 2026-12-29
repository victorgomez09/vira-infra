package services

import (
	"context"
	"errors"
	"strings"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

var (
	ErrInvalidPlacements = errors.New("invalid or duplicate placement; status and secret files are not accepted")
)

type PlacementRepository interface {
	Snapshot(context.Context, string, *uint64, bool) (*models.NodeSnapshot, error)
	ReplacePlacements(context.Context, string, []*pb.Placement) (uint64, error)
}

type Placements struct {
	repo    PlacementRepository
	secrets SecretService
}

func NewPlacements(repo PlacementRepository, secrets SecretService) Placements {
	return Placements{repo: repo, secrets: secrets}
}

func (s Placements) Observed(ctx context.Context, nodeID string) (*pb.DesiredStateUpdate, error) {
	snapshot, err := s.repo.Snapshot(ctx, nodeID, nil, true)
	if err != nil {
		return nil, err
	}
	return snapshot.Update, nil
}

func (s Placements) Desired(ctx context.Context, nodeID string, after *uint64, private bool) (*pb.DesiredStateUpdate, error) {
	snapshot, err := s.repo.Snapshot(ctx, nodeID, after, false)
	if err != nil || snapshot == nil {
		return nil, err
	}
	if len(snapshot.Secrets) == 0 {
		return snapshot.Update, nil
	}
	if !private {
		return nil, models.ErrSecretNode
	}
	opened := make(map[models.SecretVersion][]*pb.SecretFile, len(snapshot.Secrets))
	for key, encrypted := range snapshot.Secrets {
		files, err := s.secrets.Open(key.AppID, encrypted)
		if err != nil {
			return nil, err
		}
		opened[key] = files
	}
	for _, p := range snapshot.Update.Placements {
		if key, ok := snapshot.Managed[p.PlacementId]; ok {
			p.Spec.SecretFiles = opened[key]
		}
	}
	return snapshot.Update, nil
}

func (s Placements) Replace(ctx context.Context, nodeID string, placements []*pb.Placement) (uint64, error) {
	seen := make(map[string]bool, len(placements))
	for _, p := range placements {
		if !validPlacement(nodeID, p) || seen[p.PlacementId] {
			return 0, ErrInvalidPlacements
		}
		seen[p.PlacementId] = true
	}
	return s.repo.ReplacePlacements(ctx, nodeID, placements)
}

func validPlacement(nodeID string, p *pb.Placement) bool {
	spec := p.GetSpec()
	if spec == nil || !validation.Identifier.MatchString(p.PlacementId) || !validation.Identifier.MatchString(p.AppId) ||
		(p.NodeId != "" && p.NodeId != nodeID) || p.Status != nil || !validation.Identifier.MatchString(spec.AppSlug) ||
		strings.TrimSpace(spec.Image) == "" || spec.ConfigVersion == 0 ||
		spec.InternalPort == 0 || spec.InternalPort > 65535 || len(spec.SecretFiles) != 0 {
		return false
	}
	if (spec.HealthProtocol != "" && spec.HealthProtocol != "http" && spec.HealthProtocol != "tcp") ||
		(spec.HealthProtocol == "tcp" && spec.HealthPath != "") ||
		!ValidTransport(spec.TransportProtocol, spec.InternalPort, spec.HealthPort, 0, "") {
		return false
	}
	seenNames, seenPaths := make(map[string]bool, len(spec.Volumes)), make(map[string]bool, len(spec.Volumes))
	for _, volume := range spec.Volumes {
		if volume == nil {
			return false
		}
		if volume.VolumeName == "" {
			continue
		}
		if !validation.Identifier.MatchString(volume.VolumeName) || seenNames[volume.VolumeName] ||
			!validVolumeMountPath(volume.ContainerPath) || seenPaths[volume.ContainerPath] || volume.HostPath != "" {
			return false
		}
		seenNames[volume.VolumeName], seenPaths[volume.ContainerPath] = true, true
	}
	return true
}
