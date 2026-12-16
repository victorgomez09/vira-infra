package controlplane

import (
	"context"

	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
)

func (s *Store) CheckSecrets(ctx context.Context, secrets SecretService) error {
	return repository.CheckSecrets(ctx, s.db, secrets.Decrypt)
}
