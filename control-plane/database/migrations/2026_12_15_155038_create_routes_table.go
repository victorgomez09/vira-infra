package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createRoutesTable(ctx context.Context) error {
	return schema.Create(ctx, "routes", func(table *schema.Blueprint) {
		table.String("hostname").Primary()
		table.ForeignID("app_id").Constrained().CascadeOnDelete()
		table.Integer("tls_enabled").Default(1)
		table.Timestamps()
	})
}
