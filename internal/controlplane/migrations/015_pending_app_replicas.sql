CREATE TABLE pending_app_replicas (
    placement_id TEXT PRIMARY KEY NOT NULL,
    app_id TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
    node_id TEXT NOT NULL REFERENCES nodes(node_id)
);
CREATE INDEX pending_app_replicas_app ON pending_app_replicas(app_id);
