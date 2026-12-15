package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createAppsTable(ctx context.Context) error {
	return schema.Create(ctx, "apps", func(table *schema.Blueprint) {
		table.ID().Primary()
		table.String("slug").Unique()
		table.String("image")
		table.String("target_arch").Default("")
		table.Integer("desired_replicas").Default(1)
		table.Integer("min_replicas").Default(1)
		table.Integer("max_replicas").Default(1)
		table.Double("cpu_millicores").Nullable()
		table.Double("memory_bytes").Nullable()
		table.Integer("config_version").Default(1)
		table.JSON("env_json").Default("{}")
		table.JSON("volumes_json").Default("[]")
		table.Timestamps()
	})
}
