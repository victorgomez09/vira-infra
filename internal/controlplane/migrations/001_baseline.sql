CREATE TABLE IF NOT EXISTS nodes (
    node_id TEXT PRIMARY KEY NOT NULL,
    hostname TEXT NOT NULL,
    wg_ip TEXT NOT NULL,
    arch TEXT NOT NULL,
    last_heartbeat INTEGER NOT NULL,
    metrics BLOB,
    revision INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS placements (
    placement_id TEXT PRIMARY KEY NOT NULL,
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    app_id TEXT NOT NULL,
    spec BLOB NOT NULL,
    status BLOB
);
CREATE INDEX IF NOT EXISTS placements_node ON placements (node_id);
