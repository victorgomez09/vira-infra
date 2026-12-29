package controlplane

import (
	"context"
	"database/sql"
	"sync"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
)

type Store struct {
	db          *sql.DB
	reconcileCh chan struct{}
	watchMu     sync.Mutex
	watchers    map[chan struct{}]struct{}
	*repository.NodeStore
	*repository.AppStore
	*repository.PlacementStore
	*repository.JobStore
}

var errNodeNotFound = models.ErrNodeNotFound

func Open(ctx context.Context, path string) (*Store, error) {
	db, err := repository.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, reconcileCh: make(chan struct{}, 1), watchers: make(map[chan struct{}]struct{})}
	store.NodeStore = repository.NewNodeStore(db, store.notifyScheduler)
	store.AppStore = repository.NewAppStore(db, store.notifyChange)
	store.PlacementStore = repository.NewPlacementStore(db, store.notifyChange)
	store.JobStore = repository.NewJobStore(db, store.notifyScheduler)
	return store, nil
}

func (s *Store) notifyChange() {
	s.notifyScheduler()
	s.notifyAgents()
}

func (s *Store) notifyAgents() {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Store) watchChanges() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.watchMu.Lock()
	s.watchers[ch] = struct{}{}
	s.watchMu.Unlock()
	return ch, func() {
		s.watchMu.Lock()
		delete(s.watchers, ch)
		s.watchMu.Unlock()
	}
}

func (s *Store) notifyScheduler() {
	select {
	case s.reconcileCh <- struct{}{}:
	default:
	}
}

func (s *Store) Close() error {
	return s.db.Close()
}
