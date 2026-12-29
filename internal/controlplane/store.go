// Package controlplane wires the control plane layers together. Dependencies point
// inwards: handlers and proxy -> services -> models. The repository package
// implements the storage interfaces that services declare.
package controlplane

import (
	"context"
	"database/sql"

	"github.com/victorgomez09/vira-infra/internal/controlplane/events"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

type SecretService = services.SecretService

func NewSecretService(key, tokensJSON, apiToken, joinToken string) (SecretService, error) {
	return services.NewSecretService(key, tokensJSON, apiToken, joinToken)
}

// Store is the SQLite database shared by the server and its background workers.
type Store struct {
	db     *sql.DB
	events *events.Hub
	*repository.NodeStore
	*repository.AppStore
	*repository.PlacementStore
	*repository.JobStore
}

func Open(ctx context.Context, path string) (*Store, error) {
	db, err := repository.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	hub := events.NewHub()
	return &Store{
		db:             db,
		events:         hub,
		NodeStore:      repository.NewNodeStore(db, hub.NotifyScheduler),
		AppStore:       repository.NewAppStore(db, hub.NotifyChange),
		PlacementStore: repository.NewPlacementStore(db, hub.NotifyChange),
		JobStore:       repository.NewJobStore(db, hub.NotifyScheduler),
	}, nil
}

func (s *Store) CheckSecrets(ctx context.Context, secrets SecretService) error {
	return repository.CheckSecrets(ctx, s.db, secrets.Decrypt)
}

// CreateDashboardUser creates a user for local administration or an authorized administrator.
func (s *Store) CreateDashboardUser(ctx context.Context, username, role string, password []byte) error {
	return s.auth().CreateUser(ctx, username, role, password, false)
}

// ResetRouteApprovals forgets which backends the proxy had applied.
func (s *Store) ResetRouteApprovals(ctx context.Context) error {
	return s.routes().Reset(ctx)
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) auth() services.Auth {
	return services.NewAuth(repository.NewDashboardStore(s.db))
}

func (s *Store) routes() services.Routes {
	return services.NewRoutes(repository.NewRouteStore(s.db), s.events)
}
