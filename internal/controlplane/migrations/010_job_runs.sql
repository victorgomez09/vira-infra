CREATE TABLE job_runs (
    run_id TEXT PRIMARY KEY NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('job', 'cron', 'migration')),
    serial_key TEXT,
    scheduled_at INTEGER,
    app_id TEXT,
    app_version INTEGER,
    spec BLOB NOT NULL,
    secret_owner TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'assigned', 'running', 'succeeded', 'failed', 'uncertain')),
    node_id TEXT REFERENCES nodes(node_id),
    exit_code INTEGER,
    resolution TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK ((kind = 'migration' AND app_id IS NOT NULL AND app_version IS NOT NULL AND app_version > 0) OR
           (kind <> 'migration' AND app_id IS NULL AND app_version IS NULL)),
    CHECK ((status = 'queued' AND node_id IS NULL AND exit_code IS NULL) OR
           (status IN ('assigned', 'running', 'uncertain') AND node_id IS NOT NULL AND exit_code IS NULL) OR
           (status = 'succeeded' AND node_id IS NOT NULL AND exit_code IS NOT NULL AND exit_code = 0) OR
           (status = 'failed' AND node_id IS NOT NULL AND exit_code IS NOT NULL AND exit_code <> 0)),
    CHECK (kind <> 'cron' OR (serial_key IS NOT NULL AND scheduled_at IS NOT NULL))
);

CREATE UNIQUE INDEX job_runs_cron_slot ON job_runs(serial_key, scheduled_at)
    WHERE kind = 'cron';
CREATE UNIQUE INDEX job_runs_migration_revision ON job_runs(app_id, app_version)
    WHERE kind = 'migration';
CREATE INDEX job_runs_queue ON job_runs(status, created_at, run_id);
CREATE INDEX job_runs_serial ON job_runs(serial_key, status);

CREATE TABLE job_run_secrets (
    run_id TEXT NOT NULL REFERENCES job_runs(run_id) ON DELETE CASCADE,
    filename TEXT NOT NULL,
    mount_path TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    PRIMARY KEY (run_id, filename),
    UNIQUE (run_id, mount_path)
);
