package controlplane

import (
	"context"
	"database/sql"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
)

type Store struct {
	db *sql.DB
	*repository.NodeStore
	*repository.AppStore
	*repository.PlacementStore
}

var errNodeNotFound = models.ErrNodeNotFound

func Open(ctx context.Context, path string) (*Store, error) {
	db, err := repository.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	return &Store{
		db:             db,
		NodeStore:      repository.NewNodeStore(db),
		AppStore:       repository.NewAppStore(db),
		PlacementStore: repository.NewPlacementStore(db),
	}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}
