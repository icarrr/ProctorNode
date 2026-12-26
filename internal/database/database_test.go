package database

import (
	"path/filepath"
	"testing"
)

func TestOpenMigratesAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")

	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v < 1 {
		t.Fatalf("user_version = %d, want >= 1", v)
	}
	for _, table := range []string{"users", "sessions", "rooms", "enrollment_tokens", "devices", "audit_log"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing (n=%d err=%v)", table, n, err)
		}
	}
	// 0010: audit_log.exam_id is indexed and has no FK, so rows outlive a deleted exam.
	var idx int
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='index' AND name='audit_exam'").Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("index audit_exam missing (n=%d err=%v)", idx, err)
	}
	if _, err := db.Exec("INSERT INTO audit_log(created_at, actor, action, target, detail, result, exam_id) VALUES (0, 'a', 'X', '', '', 'SUCCESS', 999)"); err != nil {
		t.Fatalf("exam_id of a missing exam rejected: %v", err)
	}
	db.Close()

	// Reopening must not re-run migrations.
	db, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
}

func TestForeignKeysEnabled(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "fk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec("INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES ('x', 999, 0, 0)")
	if err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestStopCodeMigrationKeepsExistingDevices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Back to the schema before 0008, with devices in it.
	for _, q := range []string{
		"DROP TABLE settings",
		"DROP INDEX audit_exam", // undo 0010 and 0011 too, or they re-apply on top of themselves
		"ALTER TABLE audit_log DROP COLUMN exam_id",
		"ALTER TABLE users DROP COLUMN role",
		"PRAGMA user_version = 7",
		"INSERT INTO devices(id, machine_id, token_hash, name, created_at) VALUES ('a','a','a','a',0), ('b','b','b','b',0)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	var code string
	if err := db.QueryRow("SELECT (SELECT count(*) FROM devices), value FROM settings WHERE key = 'stop_code'").Scan(&n, &code); err != nil || n != 2 || len(code) != 8 {
		t.Fatalf("%d devices, code %q, want 2 and one 8-character code (%v)", n, code, err)
	}
}

func TestRoleMigrationMakesExistingOperatorsAdmins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Back to the schema before 0011_user_role, with operators in it.
	for _, q := range []string{
		"ALTER TABLE users DROP COLUMN role",
		"PRAGMA user_version = 10",
		"INSERT INTO users(username, password_hash, created_at) VALUES ('a', 'x', 0), ('b', 'x', 0)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if db, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var all, admins int
	if err := db.QueryRow("SELECT count(*), count(*) FILTER (WHERE role = 'admin') FROM users").Scan(&all, &admins); err != nil || all != 2 || admins != 2 {
		t.Fatalf("%d users, %d admins, want 2 and 2 (%v)", all, admins, err)
	}
	if _, err := db.Exec("UPDATE users SET role = 'root'"); err == nil {
		t.Fatal("role outside admin/proctor accepted")
	}
}
