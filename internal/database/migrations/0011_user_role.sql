-- Operator roles. Every existing operator becomes admin, so nobody loses access
-- on upgrade; proctors are created explicitly afterwards.
ALTER TABLE users ADD COLUMN role TEXT NOT NULL DEFAULT 'admin' CHECK (role IN ('admin', 'proctor'));
