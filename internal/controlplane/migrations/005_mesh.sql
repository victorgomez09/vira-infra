CREATE TABLE mesh_config (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    node_pool TEXT NOT NULL,
    container_pool TEXT NOT NULL
);

CREATE TABLE mesh_nodes (
    node_id TEXT PRIMARY KEY NOT NULL,
    allocation INTEGER NOT NULL UNIQUE CHECK (allocation >= 0 AND allocation < 256),
    public_key TEXT NOT NULL UNIQUE,
    endpoint TEXT NOT NULL
);
