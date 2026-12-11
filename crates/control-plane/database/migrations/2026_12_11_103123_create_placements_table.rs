use laravel::db::Transaction;

pub async fn migrate(tx: &mut Transaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("placements", |table| {
            table.uuid("id").primary();
            table.foreign_uuid("app_id").constrained().cascade_on_delete();
            table.foreign_uuid("node_id").constrained().cascade_on_delete();
            table.string("container_id").nullable();
            table.integer("host_port").default(0);
            table.integer("config_version").default(1);
            table.string("state").default("pending");
            table.string("health_status").default("starting");
            table.float("cpu_percent").default(0.0);
            table.big_integer("memory_mb").default(0);
            table.timestamps();
        })
        .await
}
