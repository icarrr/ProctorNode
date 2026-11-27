package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/protocol"
)

// updateFixture is an agent whose "executable" is a temp file, served a new
// build by a fake console.
type updateFixture struct {
	a     *Agent
	exe   string
	exits chan int
}

func newUpdateFixture(t *testing.T, build string) *updateFixture {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/install/agent/linux-amd64" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(build))
	}))
	t.Cleanup(srv.Close)
	a := newTestAgent(t, srv.URL)
	f := &updateFixture{a: a, exe: filepath.Join(t.TempDir(), "proctornode-agent"), exits: make(chan int, 1)}
	os.WriteFile(f.exe, []byte("old build"), 0o755)
	a.Executable = f.exe
	a.SmokeTest = func(context.Context, string) error { return nil }
	a.Exit = func(code int) { f.exits <- code }
	return f
}

func (f *updateFixture) content(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func noLeftovers(t *testing.T, exe string) {
	t.Helper()
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Error(".new left behind")
	}
}

func TestSelfUpdateSwapsAndExits(t *testing.T) {
	f := newUpdateFixture(t, "new build")
	res := f.a.startUpdate(protocol.AgentUpdateParams{Path: "/install/agent/linux-amd64", SHA256: sha("new build")})
	if !res.OK {
		t.Fatalf("rejected: %+v", res)
	}
	select {
	case code := <-f.exits:
		if code == 0 {
			t.Error("exit code 0 would not trigger the Windows recovery restart")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not exit after the update")
	}
	if got := f.content(t); got != "new build" {
		t.Fatalf("binary not replaced: %q", got)
	}
	if fi, _ := os.Stat(f.exe); runtime.GOOS != "windows" && fi.Mode()&0o111 == 0 {
		t.Error("new binary is not executable")
	}
	noLeftovers(t, f.exe)
}

func TestSelfUpdateKeepsOldBinaryOnFailure(t *testing.T) {
	f := newUpdateFixture(t, "tampered build")
	err := f.a.runUpdate(context.Background(), "/install/agent/linux-amd64", sha("new build"))
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("got %v", err)
	}
	if f.content(t) != "old build" {
		t.Fatal("old binary replaced despite checksum mismatch")
	}
	noLeftovers(t, f.exe)

	// A build that fails its smoke test is never swapped in.
	f = newUpdateFixture(t, "new build")
	f.a.SmokeTest = func(context.Context, string) error { return errors.New("exec format error") }
	if err := f.a.runUpdate(context.Background(), "/install/agent/linux-amd64", sha("new build")); err == nil {
		t.Fatal("smoke-test failure ignored")
	}
	if f.content(t) != "old build" {
		t.Fatal("old binary replaced despite failed smoke test")
	}
	noLeftovers(t, f.exe)

	// 404: the console has no such build.
	if err := f.a.runUpdate(context.Background(), "/install/agent/windows-arm64", sha("x")); err == nil {
		t.Fatal("404 ignored")
	}
}

func TestSelfUpdateValidationAndGuards(t *testing.T) {
	f := newUpdateFixture(t, "new build")
	for _, p := range []protocol.AgentUpdateParams{
		{Path: "/api/agent/ws", SHA256: sha("x")},
		{Path: "/install/agent/../../etc", SHA256: sha("x")},
		{Path: "/install/agent/linux-amd64", SHA256: "nothex"},
	} {
		if res := f.a.startUpdate(p); res.OK || res.Code != protocol.CodeBadRequest {
			t.Errorf("%+v accepted: %+v", p, res)
		}
	}

	// Already running that build: nothing to do.
	res := f.a.startUpdate(protocol.AgentUpdateParams{Path: "/install/agent/linux-amd64", SHA256: sha("old build")})
	if !res.OK || !strings.Contains(string(res.Data), "up_to_date") {
		t.Fatalf("same build: %+v", res)
	}

	// Only one update at a time.
	block := make(chan struct{})
	f.a.SmokeTest = func(context.Context, string) error { <-block; return nil }
	p := protocol.AgentUpdateParams{Path: "/install/agent/linux-amd64", SHA256: sha("new build")}
	if res := f.a.startUpdate(p); !res.OK {
		t.Fatalf("first update rejected: %+v", res)
	}
	if res := f.a.startUpdate(p); res.OK {
		t.Fatal("second concurrent update accepted")
	}
	close(block)
	<-f.exits
}

func TestCleanupUpdateLeftovers(t *testing.T) {
	f := newUpdateFixture(t, "")
	os.WriteFile(f.exe+".old", []byte("x"), 0o755)
	os.WriteFile(f.exe+".new", []byte("x"), 0o755)
	f.a.cleanupUpdate()
	for _, p := range []string{f.exe + ".old", f.exe + ".new"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s not removed", p)
		}
	}
	if f.content(t) != "old build" {
		t.Error("cleanup touched the running binary")
	}
}

func TestSmokeTestRunsBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	a := &Agent{}
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	os.WriteFile(good, []byte("#!/bin/sh\n[ \"$1\" = version ] && echo v1\n"), 0o755)
	if err := a.smokeTest(context.Background(), good); err != nil {
		t.Fatalf("good binary: %v", err)
	}
	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte("not a program"), 0o755)
	if err := a.smokeTest(context.Background(), bad); err == nil {
		t.Fatal("broken binary passed the smoke test")
	}
}
