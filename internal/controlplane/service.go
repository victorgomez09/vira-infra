package controlplane

import (
	"context"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type SecretService = services.SecretService
type appInput = services.AppInput

func NewSecretService(key, tokensJSON, apiToken, joinToken string) (SecretService, error) {
	return services.NewSecretService(key, tokensJSON, apiToken, joinToken)
}

var (
	errSecretsUnavailable = models.ErrSecretsUnavailable
	errSecretNode         = models.ErrSecretNode
	errInvalidSecret      = models.ErrInvalidSecret
	errInvalidApp         = models.ErrInvalidApp
	errAppNotFound        = models.ErrAppNotFound
	errSlugTaken          = models.ErrSlugTaken
	errReplicaNode        = models.ErrReplicaNode
	errSchedulingMode     = models.ErrSchedulingMode
	errDomainTaken        = models.ErrDomainTaken
	errRouteNode          = models.ErrRouteNode
	errRouteChange        = models.ErrRouteChange
	errAppDeleting        = models.ErrAppDeleting
	errPlacementTaken     = models.ErrPlacementTaken
	errInvalidPlacements  = services.ErrInvalidPlacements
)

const offlineAfter = services.OfflineAfter

type stateService struct {
	nodes      services.Nodes
	placements services.Placements
}

func (s stateService) connect(ctx context.Context, h *pb.Handshake, private bool) (*pb.DesiredStateUpdate, error) {
	if err := s.nodes.Register(ctx, h); err != nil {
		return nil, err
	}
	return s.placements.Desired(ctx, h.NodeId, nil, private)
}

func (s stateService) syncHeartbeat(ctx context.Context, nodeID string, heartbeat *pb.Heartbeat, revision uint64, private bool) (*pb.DesiredStateUpdate, error) {
	if err := s.nodes.RecordHeartbeat(ctx, nodeID, heartbeat); err != nil {
		return nil, err
	}
	return s.placements.Desired(ctx, nodeID, &revision, private)
}
