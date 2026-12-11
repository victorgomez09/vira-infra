use laravel::db::Transaction;

pub async fn migrate(tx: &mut Transaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("apps", |table| {
            table.uuid("id").primary();
            table.string("name");
            table.string("slug").unique();
            table.string("image");
            table.integer("replicas").default(1);
            table.integer("min_replicas").default(1);
            table.integer("max_replicas").default(1);
            table.float("target_cpu_percent").default(75.0);
            table.big_integer("cpu_millicores").default(500);
            table.big_integer("memory_bytes").default(268_435_456);
            table.integer("internal_port").default(80);
            table.string("health_path").default("/");
            table.integer("config_version").default(1);
            table.timestamps();
        })
        .await
}
