CREATE TABLE dashboard_users (
    username TEXT PRIMARY KEY NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'viewer')),
    password_salt BLOB NOT NULL,
    password_hash BLOB NOT NULL
);

CREATE TABLE dashboard_sessions (
    token_hash BLOB PRIMARY KEY NOT NULL,
    username TEXT NOT NULL REFERENCES dashboard_users(username) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
);
CREATE INDEX dashboard_sessions_expiry ON dashboard_sessions(expires_at);
