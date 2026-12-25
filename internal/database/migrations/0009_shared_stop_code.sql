-- One stop code for every device, changed by operators in Settings. It replaces
-- the per-device codes of 0008 and starts random, so there is no known default.
CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
INSERT INTO settings(key, value) VALUES ('stop_code', hex(randomblob(4)));
ALTER TABLE devices DROP COLUMN stop_code;
