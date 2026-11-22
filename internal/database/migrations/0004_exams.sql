-- Exam sessions and policy alerts (PRD §14–15).

CREATE TABLE exams (
    id           INTEGER PRIMARY KEY,
    name         TEXT    NOT NULL,
    room_id      INTEGER REFERENCES rooms(id) ON DELETE SET NULL,
    status       TEXT    NOT NULL DEFAULT 'preparing', -- preparing → ready → running → finishing → completed
    settings     TEXT    NOT NULL DEFAULT '{}',        -- JSON exam.Settings
    transfer_ids TEXT    NOT NULL DEFAULT '[]',        -- file transfers created when the exam became ready
    created_by   TEXT    NOT NULL,
    created_at   INTEGER NOT NULL,
    started_at   INTEGER,
    ended_at     INTEGER
);
CREATE INDEX exams_room_status ON exams(room_id, status);

CREATE TABLE alerts (
    id              INTEGER PRIMARY KEY,
    exam_id         INTEGER NOT NULL REFERENCES exams(id) ON DELETE CASCADE,
    device_id       TEXT    NOT NULL,   -- kept even if the device is later removed
    device_name     TEXT    NOT NULL,
    kind            TEXT    NOT NULL,
    name            TEXT    NOT NULL,
    detail          TEXT    NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    acknowledged_by TEXT    NOT NULL DEFAULT '',
    acknowledged_at INTEGER
);
CREATE INDEX alerts_exam ON alerts(exam_id, id);
