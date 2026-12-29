package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

func CheckSecrets(ctx context.Context, db *sql.DB, decrypt func(string, models.EncryptedSecret) ([]byte, error)) error {
	rows, err := db.QueryContext(ctx, `
		SELECT app_id, filename, mount_path, ciphertext FROM app_secrets
		UNION ALL SELECT app_id, filename, mount_path, ciphertext FROM app_revision_secrets
		UNION ALL SELECT j.secret_owner, s.filename, s.mount_path, s.ciphertext
		          FROM job_run_secrets s JOIN job_runs j ON j.run_id=s.run_id
		UNION ALL SELECT 'cron:' || cron_id, filename, mount_path, ciphertext FROM cron_job_secrets`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var appID string
		var secret models.EncryptedSecret
		if err := rows.Scan(&appID, &secret.Filename, &secret.MountPath, &secret.Ciphertext); err != nil {
			return err
		}
		content, err := decrypt(appID, secret)
		if err != nil {
			return fmt.Errorf("cannot decrypt stored secrets: %w", err)
		}
		clear(content)
	}
	return rows.Err()
}

func ReplaceSecrets(ctx context.Context, tx *sql.Tx, appID string, secrets []models.EncryptedSecret) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE app_id=?`, appID); err != nil {
		return err
	}
	for _, secret := range secrets {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app_secrets (app_id, filename, mount_path, ciphertext) VALUES (?, ?, ?, ?)`,
			appID, secret.Filename, secret.MountPath, secret.Ciphertext); err != nil {
			return err
		}
	}
	return nil
}

func NodeSecrets(ctx context.Context, tx *sql.Tx, nodeID string) (map[models.SecretVersion][]models.EncryptedSecret, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT s.app_id, 0, s.filename, s.mount_path, s.ciphertext
		FROM app_secrets s JOIN placements p ON p.managed_app_id=s.app_id
		WHERE p.node_id=? AND p.desired_version IS NULL
		UNION ALL
		SELECT DISTINCT s.app_id, s.version, s.filename, s.mount_path, s.ciphertext
		FROM app_revision_secrets s JOIN placements p ON p.managed_app_id=s.app_id AND p.desired_version=s.version
		WHERE p.node_id=?`, nodeID, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	secrets := make(map[models.SecretVersion][]models.EncryptedSecret)
	for rows.Next() {
		var key models.SecretVersion
		var secret models.EncryptedSecret
		if err := rows.Scan(&key.AppID, &key.Version, &secret.Filename, &secret.MountPath, &secret.Ciphertext); err != nil {
			return nil, err
		}
		secrets[key] = append(secrets[key], secret)
	}
	return secrets, rows.Err()
}
