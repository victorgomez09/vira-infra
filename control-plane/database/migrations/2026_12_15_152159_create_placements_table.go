package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createPlacementsTable(ctx context.Context) error {
	return schema.Create(ctx, "placements", func(table *schema.Blueprint) {
		table.ID().Primary()
		table.ForeignID("app_id").Constrained().CascadeOnDelete()
		table.ForeignID("node_id").Constrained().CascadeOnDelete()
		table.Integer("config_version").Default(1)
		table.Integer("observed_config_version").Default(1)
		table.String("state").Default("pending")
		table.String("health_status").Default("starting")
		table.Integer("host_port").Default(0)
		table.Float("cpu_percent").Default(0.0)
		table.Float("memory_mb").Default(0.0)
		table.String("error_message").Nullable()
		table.Timestamps()
	})
}
