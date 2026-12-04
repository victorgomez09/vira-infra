use rusqlite::{params, Connection, Result};

pub fn connect_to_sqlite() -> Result<Connection> {
    let conn = Connection::open("io-vira-orchestrator.db")?;
    conn.pragma_update(None, "journal_mode", &"WAL")?;
    Ok(conn)
}

pub fn apply_migrations(conn: &Connection) -> Result<()> {
    conn.execute(
        "CREATE TABLE IF NOT EXISTS apps (
            id INTEGER PRIMARY KEY,
            name TEXT NOT NULL UNIQUE,
            image TEXT NOT NULL,
            replicas INTEGER NOT NULL,
            ports TEXT NOT NULL,
            cpu_limit INTEGER,
            memory_limit INTEGER,
            config_version TEXT NOT NULL,
            created_at TEXT NOT NULL
        );",
        [],
    )?;

    conn.execute(
        "CREATE TABLE IF NOT EXISTS instances (
            id INTEGER PRIMARY KEY,
            container_id TEXT NOT NULL,
            app_id INTEGER NOT NULL,
            host_ports TEXT NOT NULL,
            status TEXT NOT NULL,
            config_version TEXT NOT NULL,
            last_seen TEXT NOT NULL
        );",
        [],
    )?;
    conn.execute(
        "UPDATE apps
         SET cpu_limit = NULLIF(cpu_limit, ''), memory_limit = NULLIF(memory_limit, '')
         WHERE cpu_limit = '' OR memory_limit = ''",
        [],
    )?;
    Ok(())
}

pub fn insert_app(conn: &Connection, name: &str, image: &str, replicas: i32, ports: &str, cpu_limit: Option<i64>, memory_limit: Option<i64>, config_version: &str, created_at: &str) -> Result<()> {
    conn.execute(
        "INSERT OR IGNORE INTO apps (name, image, replicas, ports, cpu_limit, memory_limit, config_version, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)",
        params![name, image, replicas, ports, cpu_limit, memory_limit, config_version, created_at],
    )?;
    Ok(())
}

pub fn list_apps(conn: &Connection) -> Result<Vec<(i32, String, String, i32, String, Option<i64>, Option<i64>, String, String)>> {
    let mut stmt = conn.prepare("SELECT id, name, image, replicas, ports, cpu_limit, memory_limit, config_version, created_at FROM apps")?;
    let app_iter = stmt.query_map([], |row| {
        Ok((
            row.get(0)?,
            row.get(1)?,
            row.get(2)?,
            row.get(3)?,
            row.get(4)?,
            row.get(5)?,
            row.get(6)?,
            row.get(7)?,
            row.get(8)?,
        ))
    })?;

    let mut apps = Vec::new();
    for app in app_iter {
        apps.push(app?);
    }
    Ok(apps)
}

pub fn get_last_inserted_app_id(conn: &Connection) -> i64 {
    conn.last_insert_rowid()
}
