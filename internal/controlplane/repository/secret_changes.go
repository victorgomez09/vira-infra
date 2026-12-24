package repository

import (
	"context"
	"database/sql"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

func PatchSecrets(ctx context.Context, tx *sql.Tx, appID string, changes models.SecretChanges) error {
	rows, err := tx.QueryContext(ctx, `SELECT filename, mount_path, ciphertext FROM app_secrets WHERE app_id=?`, appID)
	if err != nil {
		return err
	}
	existing := make(map[string]models.EncryptedSecret)
	for rows.Next() {
		var secret models.EncryptedSecret
		if err := rows.Scan(&secret.Filename, &secret.MountPath, &secret.Ciphertext); err != nil {
			rows.Close()
			return err
		}
		existing[secret.Filename] = secret
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, name := range changes.Delete {
		if _, ok := existing[name]; !ok {
			return models.ErrInvalidSecret
		}
		delete(existing, name)
	}
	for _, secret := range changes.Upsert {
		existing[secret.Filename] = secret
	}
	secrets := make([]models.EncryptedSecret, 0, len(existing))
	paths := make(map[string]bool, len(existing))
	var size int
	for _, secret := range existing {
		// GCMWithRandomNonce stores a 12-byte nonce and a 16-byte tag.
		const overhead = 28
		if len(secret.Ciphertext) < overhead || paths[secret.MountPath] {
			return models.ErrInvalidSecret
		}
		paths[secret.MountPath] = true
		size += len(secret.Ciphertext) - overhead
		if size > 256<<10 {
			return models.ErrInvalidSecret
		}
		secrets = append(secrets, secret)
	}
	return ReplaceSecrets(ctx, tx, appID, secrets)
}
