CREATE UNIQUE INDEX apps_domain ON apps(json_extract(config, '$.domain'))
    WHERE json_extract(config, '$.domain') IS NOT NULL AND json_extract(config, '$.domain') <> '';

ALTER TABLE nodes ADD COLUMN route_coordination INTEGER NOT NULL DEFAULT 0;
ALTER TABLE placements ADD COLUMN route_draining INTEGER NOT NULL DEFAULT 0;

CREATE TABLE route_approvals (
    placement_id TEXT PRIMARY KEY NOT NULL REFERENCES placements(placement_id) ON DELETE CASCADE,
    node_id TEXT NOT NULL,
    version INTEGER NOT NULL,
    container_id TEXT NOT NULL,
    rejected INTEGER NOT NULL DEFAULT 0,
    request_id TEXT NOT NULL
);

CREATE TABLE route_drains (
    placement_id TEXT PRIMARY KEY NOT NULL REFERENCES placements(placement_id) ON DELETE CASCADE,
    started_at INTEGER NOT NULL
);

CREATE TABLE route_deletions (
    app_id TEXT PRIMARY KEY NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE
);
