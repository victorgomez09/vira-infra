CREATE TABLE cron_jobs (
    cron_id TEXT PRIMARY KEY NOT NULL,
    schedule TEXT NOT NULL,
    spec BLOB NOT NULL,
    next_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE cron_job_secrets (
    cron_id TEXT NOT NULL REFERENCES cron_jobs(cron_id) ON DELETE CASCADE,
    filename TEXT NOT NULL,
    mount_path TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    PRIMARY KEY (cron_id, filename),
    UNIQUE (cron_id, mount_path)
);
