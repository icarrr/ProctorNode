-- File distribution (PRD §16–17).

CREATE TABLE files (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL,          -- original base name, shown to operators
    size        INTEGER NOT NULL,
    sha256      TEXT    NOT NULL,
    stored_name TEXT    NOT NULL UNIQUE,   -- random name under <data>/files
    uploaded_by TEXT    NOT NULL,
    created_at  INTEGER NOT NULL
);

CREATE TABLE transfers (
    id         INTEGER PRIMARY KEY,
    file_id    INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    dest_dir   TEXT    NOT NULL DEFAULT '',  -- '' = agent default directory
    created_by TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);

-- status: queued → sent → downloading → done | failed
CREATE TABLE transfer_targets (
    transfer_id INTEGER NOT NULL REFERENCES transfers(id) ON DELETE CASCADE,
    device_id   TEXT    NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    status      TEXT    NOT NULL DEFAULT 'queued',
    bytes       INTEGER NOT NULL DEFAULT 0,
    error       TEXT    NOT NULL DEFAULT '',
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (transfer_id, device_id)
);
CREATE INDEX transfer_targets_device ON transfer_targets(device_id, status);
