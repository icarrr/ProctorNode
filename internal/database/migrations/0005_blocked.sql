-- Open enrollment: any agent may register as a pending device, so operators
-- need a way to keep a machine out. A blocked machine_id cannot register.
-- enrollment_tokens is no longer used (kept: there is no down-migration).

CREATE TABLE blocked_machines (
    machine_id TEXT    PRIMARY KEY,
    hostname   TEXT    NOT NULL DEFAULT '',
    blocked_by TEXT    NOT NULL DEFAULT '',
    blocked_at INTEGER NOT NULL
);
