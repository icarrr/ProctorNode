package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func (h *harness) get(path string) (int, string) {
	h.t.Helper()
	resp, err := http.Get(h.ts.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestInstallScripts(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	bin := []byte("fake agent binary")
	if err := os.WriteFile(filepath.Join(dir, "proctornode-agent-linux-amd64"), bin, 0o755); err != nil {
		t.Fatal(err)
	}
	h.srv.AgentsDir = dir
	h.srv.Info.Fingerprint = "AB:CD:EF"
	h.srv.Info.SPKIPin = "cGlu"

	ctx := context.Background()
	token, rec, err := h.srv.Auth.CreateEnrollmentToken(ctx, "Room A", 0)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	wantSum := hex.EncodeToString(sum[:])

	code, sh := h.get("/install/" + token + ".sh")
	if code != 200 {
		t.Fatalf("sh script: %d %s", code, sh)
	}
	for _, want := range []string{token, "AB:CD:EF", "PIN='cGlu'", h.ts.URL, "amd64) SHA256='" + wantSum + "'"} {
		if !strings.Contains(sh, want) {
			t.Errorf("sh script lacks %q", want)
		}
	}
	if strings.Contains(sh, "arm64) SHA256") {
		t.Error("sh script offers arm64 although no binary exists")
	}
	if out, err := exec.Command("sh", "-n", "-c", sh).CombinedOutput(); err != nil {
		t.Errorf("sh script syntax: %v %s", err, out)
	}

	code, ps := h.get("/install/" + token + ".ps1")
	if code != 200 || !strings.Contains(ps, "$FingerprintHex = 'ABCDEF'") || !strings.Contains(ps, token) {
		t.Fatalf("ps1 script: %d %s", code, ps)
	}
	if strings.Contains(ps, "'amd64' =") {
		t.Error("ps1 script offers a windows binary that does not exist")
	}

	// Script fetches are audited; uses are only counted at registration.
	if list, _ := h.srv.Auth.ListEnrollmentTokens(ctx); list[0].Uses != 0 {
		t.Errorf("fetching the script counted a use: %d", list[0].Uses)
	}

	if code, _ := h.get("/install/agent/linux-amd64"); code != 200 {
		t.Errorf("binary download: %d", code)
	}
	if code, _ := h.get("/install/agent/linux-arm64"); code != 404 {
		t.Errorf("missing binary: %d, want 404", code)
	}
	if code, _ := h.get("/install/agent/..%2f..%2fetc-passwd"); code != 404 {
		t.Errorf("unknown platform: %d, want 404", code)
	}
	for _, p := range []string{"/install/nope.sh", "/install/" + token + ".exe", "/install/" + token} {
		if code, _ := h.get(p); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}

	if err := h.srv.Auth.RevokeEnrollmentToken(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := h.get("/install/" + token + ".sh"); code != 404 {
		t.Errorf("revoked token: %d, want 404", code)
	}
}

func TestInstallHostHeaderRejected(t *testing.T) {
	h := newHarness(t)
	token, _, _ := h.srv.Auth.CreateEnrollmentToken(context.Background(), "", 0)
	req, _ := http.NewRequest("GET", h.ts.URL+"/install/"+token+".sh", nil)
	req.Host = "evil'$(id)"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return // the client refused the header itself: fine
	}
	resp.Body.Close()
	if resp.StatusCode == 200 {
		t.Fatal("a Host header with quotes must not be rendered into the script")
	}
}

func TestBuildSetupCommands(t *testing.T) {
	c := BuildSetupCommands("https://10.0.0.5:8443/", "TOK", "ab:cd", "PIN=")
	if c.Linux != "curl -fsSk --pinnedpubkey 'sha256//PIN=' https://10.0.0.5:8443/install/TOK.sh | sudo sh" {
		t.Errorf("linux: %s", c.Linux)
	}
	if !strings.Contains(c.Windows, "-eq 'ABCD'") || !strings.HasSuffix(c.Windows, "iex (iwr -useb https://10.0.0.5:8443/install/TOK.ps1).Content") {
		t.Errorf("windows: %s", c.Windows)
	}
	plain := BuildSetupCommands("http://10.0.0.5:8080", "TOK", "", "")
	if plain.Linux != "curl -fsS http://10.0.0.5:8080/install/TOK.sh | sudo sh" {
		t.Errorf("plain linux: %s", plain.Linux)
	}
}
