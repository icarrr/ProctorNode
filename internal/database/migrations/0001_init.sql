CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT    NOT NULL UNIQUE,
    password_hash TEXT    NOT NULL,
    created_at    INTEGER NOT NULL
);

CREATE TABLE sessions (
    token_hash TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);

CREATE TABLE rooms (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL UNIQUE,
    created_at INTEGER NOT NULL
);

-- Enrollment tokens are reusable until they expire or are revoked, so one
-- token can enroll a whole room during deployment.
CREATE TABLE enrollment_tokens (
    id         INTEGER PRIMARY KEY,
    token_hash TEXT    NOT NULL UNIQUE,
    label      TEXT    NOT NULL DEFAULT '',
    expires_at INTEGER,          -- NULL = never
    revoked    INTEGER NOT NULL DEFAULT 0,
    uses       INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

CREATE TABLE devices (
    id           TEXT    PRIMARY KEY,        -- random id issued at registration
    machine_id   TEXT    NOT NULL UNIQUE,    -- stable OS host id, dedupes re-registration
    token_hash   TEXT    NOT NULL,
    name         TEXT    NOT NULL,
    hostname     TEXT    NOT NULL DEFAULT '',
    os           TEXT    NOT NULL DEFAULT '',
    os_version   TEXT    NOT NULL DEFAULT '',
    arch         TEXT    NOT NULL DEFAULT '',
    agent_type   TEXT    NOT NULL DEFAULT 'native',
    agent_version TEXT   NOT NULL DEFAULT '',
    ip           TEXT    NOT NULL DEFAULT '',
    capabilities TEXT    NOT NULL DEFAULT '{}',  -- JSON
    approved     INTEGER NOT NULL DEFAULT 0,
    room_id      INTEGER REFERENCES rooms(id) ON DELETE SET NULL,
    last_seen    INTEGER,
    created_at   INTEGER NOT NULL
);
CREATE INDEX devices_room ON devices(room_id);

CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY,
    created_at INTEGER NOT NULL,
    actor      TEXT    NOT NULL,   -- username, or "system"
    action     TEXT    NOT NULL,   -- e.g. APPROVE_DEVICE
    target     TEXT    NOT NULL DEFAULT '',
    detail     TEXT    NOT NULL DEFAULT '',
    result     TEXT    NOT NULL DEFAULT 'SUCCESS'
);
CREATE INDEX audit_created ON audit_log(created_at);
