CREATE TABLE builds (
    build_id TEXT PRIMARY KEY NOT NULL,
    slug TEXT NOT NULL,
    manifest BLOB NOT NULL,
    repository TEXT NOT NULL,
    revision TEXT NOT NULL,
    image TEXT NOT NULL,
    artifact TEXT,
    registry TEXT NOT NULL,
    arch TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('queued', 'building', 'published', 'succeeded', 'failed')),
    node_id TEXT,
    lease TEXT,
    lease_until INTEGER,
    error TEXT,
    app_id TEXT,
    expected_version INTEGER,
    created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX builds_active_slug ON builds(slug)
    WHERE status IN ('queued', 'building', 'published');
