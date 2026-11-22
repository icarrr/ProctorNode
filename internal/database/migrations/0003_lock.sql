-- Desired lock state per device. The console is the source of truth and
-- resends it on every agent connect, so locks survive reboots and outages.
ALTER TABLE devices ADD COLUMN lock_desired INTEGER NOT NULL DEFAULT 0;
ALTER TABLE devices ADD COLUMN lock_message TEXT    NOT NULL DEFAULT '';
