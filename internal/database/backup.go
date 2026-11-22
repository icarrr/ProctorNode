package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Backup writes a consistent copy of the live database to dest using
// VACUUM INTO, which is safe while the console keeps running. dest must not exist.
func Backup(ctx context.Context, db *sql.DB, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%s already exists", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		return fmt.Errorf("backup to %s: %w", dest, err)
	}
	return nil
}

const backupPrefix = "proctornode-"

// RotateBackup writes <dir>/proctornode-YYYYMMDD-HHMMSS.db and deletes all
// but the newest keep backups. It returns the new file's path.
func RotateBackup(ctx context.Context, db *sql.DB, dir string, keep int, now time.Time) (string, error) {
	dest := filepath.Join(dir, backupPrefix+now.Format("20060102-150405")+".db")
	if err := Backup(ctx, db, dest); err != nil {
		return "", err
	}
	list, err := ListBackups(dir)
	if err != nil {
		return dest, err
	}
	for i := keep; i < len(list); i++ {
		os.Remove(list[i])
	}
	return dest, nil
}

// ListBackups returns backup files in dir, newest first.
func ListBackups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), backupPrefix) && strings.HasSuffix(e.Name(), ".db") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	// The timestamp in the name sorts chronologically.
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// LatestBackupAge reports how old the newest backup is (ok=false if none).
func LatestBackupAge(dir string, now time.Time) (time.Duration, bool) {
	list, err := ListBackups(dir)
	if err != nil || len(list) == 0 {
		return 0, false
	}
	fi, err := os.Stat(list[0])
	if err != nil {
		return 0, false
	}
	return now.Sub(fi.ModTime()), true
}
