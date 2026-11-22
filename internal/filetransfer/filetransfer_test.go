package filetransfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
)

func setup(t *testing.T) (*Store, *device.Store) {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(filepath.Join(dir, "ft.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db, filepath.Join(dir, "files")), device.NewStore(db)
}

func TestCleanNameAndDestDir(t *testing.T) {
	cases := map[string]string{
		"exam.pdf":               "exam.pdf",
		"../../etc/passwd":       "passwd",
		`C:\Users\op\exam.pdf`:   "exam.pdf",
		"  spaced name.docx  ":   "spaced name.docx",
		"folder/sub/config.json": "config.json",
	}
	for in, want := range cases {
		got, err := CleanName(in)
		if err != nil || got != want {
			t.Errorf("CleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "..", "dir/", `a\..`, "."} {
		if _, err := CleanName(bad); err == nil {
			t.Errorf("CleanName(%q) accepted", bad)
		}
	}
	for _, ok := range []string{"", "/srv/exams", `C:\Exams`, "D:/x", `\\server\share`} {
		if !ValidDestDir(ok) {
			t.Errorf("ValidDestDir(%q) = false", ok)
		}
	}
	for _, bad := range []string{"relative", "..", `Exams\x`} {
		if ValidDestDir(bad) {
			t.Errorf("ValidDestDir(%q) = true", bad)
		}
	}
}

func TestUploadHashesAndEnforcesLimit(t *testing.T) {
	s, _ := setup(t)
	ctx := context.Background()
	body := strings.Repeat("exam content ", 1000)
	f, err := s.Upload(ctx, "../exam.pdf", strings.NewReader(body), "admin")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	if f.Name != "exam.pdf" || f.Size != int64(len(body)) || f.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("file = %+v", f)
	}
	r, err := s.Open(f)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if string(got) != body {
		t.Fatal("stored content differs")
	}

	s.MaxSize = 10
	if _, err := s.Upload(ctx, "big.bin", strings.NewReader("0123456789AB"), "admin"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over limit: %v", err)
	}
	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %d entries", len(entries))
	}

	if _, err := s.DeleteFile(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, f.storedName)); !os.IsNotExist(err) {
		t.Fatal("content not removed on delete")
	}
}

func TestTransferLifecycle(t *testing.T) {
	s, devs := setup(t)
	ctx := context.Background()
	a, _, _ := devs.Register(ctx, device.Registration{MachineID: "a", Hostname: "PC-A"})
	b, _, _ := devs.Register(ctx, device.Registration{MachineID: "b", Hostname: "PC-B"})
	f, _ := s.Upload(ctx, "exam.pdf", strings.NewReader("hello"), "admin")

	if _, err := s.CreateTransfer(ctx, f.ID, []string{a}, "relative/dir", "admin"); !errors.Is(err, ErrBadDestDir) {
		t.Fatalf("bad dest: %v", err)
	}
	tr, err := s.CreateTransfer(ctx, f.ID, []string{a, b, a}, "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Targets) != 2 || tr.Targets[0].DeviceName != "PC-A" || tr.Targets[0].Status != protocol.TransferQueued {
		t.Fatalf("transfer = %+v", tr)
	}

	pend, _ := s.Pending(ctx, a)
	if len(pend) != 1 || pend[0].Name != "exam.pdf" || pend[0].SHA256 != f.SHA256 {
		t.Fatalf("pending = %+v", pend)
	}

	// Access control: only targets may fetch.
	c, _, _ := devs.Register(ctx, device.Registration{MachineID: "c", Hostname: "PC-C"})
	if _, err := s.FileForTarget(ctx, tr.ID, c); !errors.Is(err, ErrNotTarget) {
		t.Fatalf("non-target: %v", err)
	}
	if got, err := s.FileForTarget(ctx, tr.ID, a); err != nil || got.ID != f.ID {
		t.Fatalf("target: %+v %v", got, err)
	}

	s.UpdateTarget(ctx, tr.ID, a, protocol.TransferDone, 5, "")
	// A late progress message must not undo "done".
	if err := s.UpdateTarget(ctx, tr.ID, a, protocol.TransferDownloading, 3, ""); !errors.Is(err, ErrNotTarget) {
		t.Fatalf("late progress: %v", err)
	}
	s.UpdateTarget(ctx, tr.ID, b, protocol.TransferFailed, 0, "disk full")
	if pend, _ := s.Pending(ctx, a); len(pend) != 0 {
		t.Fatalf("done target still pending: %+v", pend)
	}

	ids, err := s.Retry(ctx, tr.ID)
	if err != nil || len(ids) != 1 || ids[0] != b {
		t.Fatalf("retry = %v %v", ids, err)
	}
	if pend, _ := s.Pending(ctx, b); len(pend) != 1 {
		t.Fatal("retried target not pending")
	}

	list, _ := s.ListTransfers(ctx, c, 10)
	if len(list) != 0 {
		t.Fatalf("device filter: %+v", list)
	}
	list, _ = s.ListTransfers(ctx, "", 10)
	if len(list) != 1 || len(list[0].Targets) != 2 {
		t.Fatalf("list: %+v", list)
	}

	// Removing a device removes its targets; deleting the file removes history.
	devs.Delete(ctx, a)
	got, _ := s.GetTransfer(ctx, tr.ID)
	if len(got.Targets) != 1 {
		t.Fatalf("targets after device delete: %+v", got.Targets)
	}
	s.DeleteFile(ctx, f.ID)
	if _, err := s.GetTransfer(ctx, tr.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transfer after file delete: %v", err)
	}
}
