ALTER TABLE nodes ADD COLUMN self_fencing INTEGER NOT NULL DEFAULT 0;

CREATE TABLE app_scheduling (
    app_id TEXT PRIMARY KEY NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    min_replicas INTEGER NOT NULL,
    max_replicas INTEGER NOT NULL,
    target_cpu_percent INTEGER NOT NULL,
    desired_replicas INTEGER NOT NULL,
    last_scale_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE app_revisions (
    app_id TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    version INTEGER NOT NULL,
    config BLOB NOT NULL,
    PRIMARY KEY (app_id, version)
);

CREATE TABLE app_revision_secrets (
    app_id TEXT NOT NULL,
    version INTEGER NOT NULL,
    filename TEXT NOT NULL,
    mount_path TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    PRIMARY KEY (app_id, version, filename),
    FOREIGN KEY (app_id, version) REFERENCES app_revisions(app_id, version) ON DELETE CASCADE
);

ALTER TABLE placements ADD COLUMN desired_version INTEGER;
ALTER TABLE placements ADD COLUMN rollout_from_version INTEGER;
