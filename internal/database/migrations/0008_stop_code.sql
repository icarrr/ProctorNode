-- Code an operator reads out so someone at the PC can run
-- `proctornode-agent stop` or `uninstall`. Different for every device.
ALTER TABLE devices ADD COLUMN stop_code TEXT NOT NULL DEFAULT '';
UPDATE devices SET stop_code = hex(randomblob(4));
