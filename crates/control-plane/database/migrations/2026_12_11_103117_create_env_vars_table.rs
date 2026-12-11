use laravel::db::Transaction;

pub async fn migrate(tx: &mut Transaction<'_>) -> laravel::Result<()> {
    tx.schema()
        .create("env_vars", |table| {
            table.uuid("id").primary();
            table.foreign_uuid("app_id").constrained().cascade_on_delete();
            table.string("key");
            table.binary("value_ciphertext");
            table.binary("nonce");
            table.boolean("is_secret").default(false);
            table.boolean("is_file").default(false);
            table.string("mount_path").nullable();
            table.unique(&["app_id", "key"]);
            table.timestamps();
        })
        .await
}
