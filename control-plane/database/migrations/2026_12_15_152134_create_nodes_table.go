package migrations

import (
	"context"

	"go.laravel.com/schema"
)

func createNodesTable(ctx context.Context) error {
	return schema.Create(ctx, "nodes", func(table *schema.Blueprint) {
		table.ID().Primary()
		table.String("hostname").Unique()
		table.String("wg_ip")
		table.String("arch")
		table.String("status").Default("offline")
		table.Double("cpu_cores").Nullable()
		table.Double("cpu_used").Nullable()
		table.Double("ram_total_mb").Nullable()
		table.Double("ram_free_mb").Nullable()
		table.Double("disk_total_mb").Nullable()
		table.Double("disk_free_mb").Nullable()
		table.Double("temp_celsius").Nullable()
		table.Timestamp("last_heartbeat_at").Nullable()
		table.Timestamps()
	})
}
