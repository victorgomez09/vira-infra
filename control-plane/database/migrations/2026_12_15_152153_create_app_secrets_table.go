package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createAppSecretsTable(ctx context.Context) error {
	return schema.Create(ctx, "app_secrets", func(table *schema.Blueprint) {
		table.ID().Primary()
		table.ForeignID("app_id").Constrained().CascadeOnDelete()
		table.String("filename").Unique()
		table.String("mount_path")
		table.JSONB("encrypted_content")
		table.Timestamps()
	})
}
