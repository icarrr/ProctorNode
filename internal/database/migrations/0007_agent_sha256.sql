-- SHA-256 of the native agent's running binary, reported in Hello. The console
-- compares it with its own agent builds to show "Update available".
ALTER TABLE devices ADD COLUMN agent_sha256 TEXT NOT NULL DEFAULT '';
