package console

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInitialPasswordFileLifecycle(t *testing.T) {
	ctx := context.Background()
	app, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	pw, err := app.EnsureAdmin(ctx)
	if err != nil || pw == "" {
		t.Fatalf("EnsureAdmin: %q %v", pw, err)
	}
	fi, err := os.Stat(app.InitialPasswordFile())
	if err != nil {
		t.Fatal("password file not written:", err)
	}
	// Windows has ACLs, not mode bits: Go reports 0666 for any writable file there.
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("password file mode %v, want 0600", fi.Mode().Perm())
	}
	b, _ := os.ReadFile(app.InitialPasswordFile())
	if !strings.Contains(string(b), "username: admin") || !strings.Contains(string(b), "password: "+pw) {
		t.Fatalf("file content: %q", b)
	}
	if !app.Auth.CheckPassword(ctx, "admin", pw) {
		t.Fatal("saved password does not work")
	}

	// Still valid: start-up cleanup keeps it; a second EnsureAdmin creates nothing.
	app.CleanupInitialPassword(ctx)
	if _, err := os.Stat(app.InitialPasswordFile()); err != nil {
		t.Fatal("valid password file was removed")
	}
	if again, _ := app.EnsureAdmin(ctx); again != "" {
		t.Fatal("EnsureAdmin created a second admin")
	}

	// Renamed ("admin" handed to a named operator): the password still works, so keep it.
	users, _ := app.Auth.ListUsers(ctx)
	if _, err := app.Auth.RenameUser(ctx, users[0].ID, "budi"); err != nil {
		t.Fatal(err)
	}
	app.CleanupInitialPassword(ctx)
	if _, err := os.Stat(app.InitialPasswordFile()); err != nil {
		t.Fatal("password file removed after a rename, though it still logs in")
	}

	// Changed by any means: cleanup removes it.
	if err := app.Auth.SetPassword(ctx, "budi", "a-new-password"); err != nil {
		t.Fatal(err)
	}
	app.CleanupInitialPassword(ctx)
	if _, err := os.Stat(app.InitialPasswordFile()); !os.IsNotExist(err) {
		t.Fatal("stale password file not removed")
	}
}

func TestPublicURLConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for in, want := range map[string]string{
		"https://p.example.com": "https://p.example.com", "https://p.example.com/": "https://p.example.com",
		"http://p.example.com": "", "https://p.example.com/x": "", "https://p.example.com:8443": "", "p.example.com": "", "https://a'b": "",
	} {
		os.WriteFile(path, []byte("public_url: \""+in+"\"\n"), 0o600)
		cfg, err := LoadConfig(path)
		if (err == nil) != (want != "") || (err == nil && cfg.PublicURL != want) {
			t.Errorf("%s: %q, %v", in, cfg.PublicURL, err)
		}
	}
}
