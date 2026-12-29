// Package rpc is the gRPC adapter used by the agents.
package rpc

import (
	"errors"
	"log"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Changes signals when the desired state of the nodes may have changed.
type Changes interface {
	WatchChanges() (<-chan struct{}, func())
}

type Server struct {
	pb.UnimplementedClusterControlServer
	Sync      services.Sync
	Builds    services.Builds
	Jobs      services.JobAgents
	Mesh      *services.Mesh // nil when the managed mesh is disabled
	Secrets   services.SecretService
	Settings  *services.Settings
	JoinToken [32]byte
	Changes   Changes
}

var kindCodes = map[models.ErrorKind]codes.Code{
	models.KindInvalid:         codes.InvalidArgument,
	models.KindNotFound:        codes.NotFound,
	models.KindUnauthenticated: codes.Unauthenticated,
	models.KindForbidden:       codes.PermissionDenied,
	models.KindPrecondition:    codes.FailedPrecondition,
	models.KindExhausted:       codes.ResourceExhausted,
	models.KindAlreadyExists:   codes.AlreadyExists,
}

// ruleStatus converts a business rule violation; it reports false for other errors.
func ruleStatus(err error) (error, bool) {
	rule, ok := errors.AsType[*models.Error](err)
	if !ok {
		return nil, false
	}
	code, ok := kindCodes[rule.Kind]
	if !ok {
		return nil, false
	}
	return status.Error(code, rule.Message), true
}

func storageError(prefix string, err error) error {
	if converted, ok := ruleStatus(err); ok {
		return converted
	}
	log.Printf("%s storage: %v", prefix, err)
	return status.Error(codes.Internal, prefix+" storage unavailable")
}
