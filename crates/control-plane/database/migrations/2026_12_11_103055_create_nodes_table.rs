use laravel::db::Transaction;

pub async fn migrate(tx: &mut Transaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("nodes", |table| {
            table.uuid("id").primary();
            table.string("hostname");
            table.string("wg_ip");
            table.string("arch");
            table.string("status").default("offline");
            table.integer("cpu_cores").default(0);
            table.float("cpu_used_percent").default(0.0);
            table.big_integer("ram_total_mb").default(0);
            table.big_integer("ram_free_mb").default(0);
            table.big_integer("disk_free_gb").default(0);
            table.float("temp_celsius").default(0.0);
            table.big_integer("last_seen");
            table.timestamps();
        })
        .await
}
