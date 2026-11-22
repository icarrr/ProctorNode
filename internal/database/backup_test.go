package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupAndRotation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO rooms(name, created_at) VALUES ('Room A', 1)"); err != nil {
		t.Fatal(err)
	}

	backups := filepath.Join(dir, "backups")
	start := time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)
	var last string
	for i := 0; i < 9; i++ {
		last, err = RotateBackup(ctx, db, backups, 7, start.Add(time.Duration(i)*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
	}
	list, _ := ListBackups(backups)
	if len(list) != 7 || list[0] != last {
		t.Fatalf("kept %d backups, newest %s (want %s)", len(list), list[0], last)
	}

	// The copy is a working database with the data.
	copyDB, err := Open(last)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var name string
	if err := copyDB.QueryRow("SELECT name FROM rooms").Scan(&name); err != nil || name != "Room A" {
		t.Fatalf("backup content: %q %v", name, err)
	}

	if err := Backup(ctx, db, last); err == nil {
		t.Fatal("overwrote an existing backup")
	}
	if age, ok := LatestBackupAge(backups, time.Now()); !ok || age > time.Minute {
		t.Fatalf("latest age: %v %v", age, ok)
	}
}
