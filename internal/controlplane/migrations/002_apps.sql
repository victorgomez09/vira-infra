CREATE TABLE apps (
    app_id TEXT PRIMARY KEY NOT NULL,
    slug TEXT NOT NULL UNIQUE,
    config BLOB NOT NULL,
    config_version INTEGER NOT NULL CHECK (config_version BETWEEN 1 AND 4294967295)
);
CREATE TABLE app_secrets (
    app_id TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    filename TEXT NOT NULL,
    mount_path TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    PRIMARY KEY (app_id, filename),
    UNIQUE (app_id, mount_path)
);
CREATE TABLE placements_v2 (
    placement_id TEXT PRIMARY KEY NOT NULL,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    app_id TEXT NOT NULL,
    spec BLOB,
    status BLOB,
    managed_app_id TEXT REFERENCES apps(app_id) ON DELETE CASCADE,
    CHECK ((managed_app_id IS NULL AND spec IS NOT NULL)
        OR (managed_app_id IS NOT NULL AND managed_app_id = app_id AND spec IS NULL))
);
INSERT INTO placements_v2 (placement_id, node_id, app_id, spec, status)
    SELECT placement_id, node_id, app_id, spec, status FROM placements;
DROP TABLE placements;
ALTER TABLE placements_v2 RENAME TO placements;
CREATE INDEX placements_node ON placements (node_id);
CREATE INDEX placements_managed_app ON placements (managed_app_id);
