-- Desired keep-awake state per device (operator toggle, like lock_desired).
-- The console resends it on every agent connect; agents hold it with the
-- OS keep-awake API (never by moving the cursor).
ALTER TABLE devices ADD COLUMN keep_awake INTEGER NOT NULL DEFAULT 0;
