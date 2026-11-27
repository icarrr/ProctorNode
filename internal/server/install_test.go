package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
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

	sum := sha256.Sum256(bin)
	wantSum := hex.EncodeToString(sum[:])

	// No token: anyone may fetch the script; the device is approved later.
	code, sh := h.get("/install/linux.sh")
	if code != 200 {
		t.Fatalf("sh script: %d %s", code, sh)
	}
	for _, want := range []string{"AB:CD:EF", "PIN='cGlu'", h.ts.URL, "amd64) SHA256='" + wantSum + "'"} {
		if !strings.Contains(sh, want) {
			t.Errorf("sh script lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(sh), "enroll-token") {
		t.Error("sh script still passes an enrollment token")
	}
	if strings.Contains(sh, "arm64) SHA256") {
		t.Error("sh script offers arm64 although no binary exists")
	}
	if out, err := exec.Command("sh", "-n", "-c", sh).CombinedOutput(); err != nil {
		t.Errorf("sh script syntax: %v %s", err, out)
	}

	code, ps := h.get("/install/windows.ps1")
	if code != 200 || !strings.Contains(ps, "$FingerprintHex = 'ABCDEF'") || strings.Contains(strings.ToLower(ps), "enroll-token") {
		t.Fatalf("ps1 script: %d %s", code, ps)
	}
	if strings.Contains(ps, "'amd64' =") {
		t.Error("ps1 script offers a windows binary that does not exist")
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
	for _, p := range []string{"/install/nope.sh", "/install/linux.ps1", "/install/windows.sh", "/install/linux"} {
		if code, _ := h.get(p); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
}

func TestInstallHostHeaderRejected(t *testing.T) {
	h := newHarness(t)
	req, _ := http.NewRequest("GET", h.ts.URL+"/install/linux.sh", nil)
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
	c := BuildSetupCommands("https://10.0.0.5:8443/", "ab:cd", "PIN=")
	if c.Linux != "curl -fsSk --pinnedpubkey 'sha256//PIN=' https://10.0.0.5:8443/install/linux.sh | sudo sh" {
		t.Errorf("linux: %s", c.Linux)
	}
	if !strings.Contains(c.Windows, "-eq 'ABCD'") || !strings.HasSuffix(c.Windows, "iex (iwr -useb https://10.0.0.5:8443/install/windows.ps1).Content") {
		t.Errorf("windows: %s", c.Windows)
	}
	plain := BuildSetupCommands("http://10.0.0.5:8080", "", "")
	if plain.Linux != "curl -fsS http://10.0.0.5:8080/install/linux.sh | sudo sh" {
		t.Errorf("plain linux: %s", plain.Linux)
	}
}

func TestChromebookSetupOverPlainHTTP(t *testing.T) {
	h := newHarness(t)
	h.srv.ExtensionFS = fstest.MapFS{
		"manifest.json":     {Data: []byte(`{"manifest_version":3}`)},
		"src/background.js": {Data: []byte("// bg")},
	}
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.invalid"+r.URL.Path, http.StatusTemporaryRedirect)
	})
	plain := httptest.NewServer(h.srv.PlainHandler(redirect))
	defer plain.Close()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (*http.Response, []byte) {
		resp, err := noFollow.Get(plain.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}

	resp, page := get("/chromebook")
	if resp.StatusCode != 200 || !strings.Contains(string(page), `href="/install/chromebook.zip"`) || !strings.Contains(string(page), plain.URL) {
		t.Fatalf("setup page: %d %s", resp.StatusCode, page)
	}

	if strings.Contains(string(page), "Update the ProctorNode agent") {
		t.Error("setup page shows update steps without ?update")
	}
	// Update mode (opened by the extension for "Update agent"); junk versions fall back to setup.
	if _, up := get("/chromebook?update=0.4.1"); !strings.Contains(string(up), "Update the ProctorNode agent") || !strings.Contains(string(up), "0.4.1") {
		t.Errorf("update page: %s", up)
	}
	if _, up := get("/chromebook?update=%3Cscript%3E"); strings.Contains(string(up), "Update the ProctorNode agent") {
		t.Error("invalid version accepted")
	}

	if !strings.Contains(string(page), `href="/brand/obsidian-tokens.css"`) {
		t.Errorf("setup page lacks the shared theme")
	}
	// The page is served on :8080, so its theme assets must be too.
	for _, p := range []string{"/brand/obsidian-tokens.css", "/brand/fonts.css", "/brand/setup.css", "/brand/theme.js", "/brand/logo.svg"} {
		if resp, _ := get(p); resp.StatusCode != 200 {
			t.Errorf("plain %s: %d", p, resp.StatusCode)
		}
	}

	resp, body := get("/install/chromebook.zip")
	if resp.StatusCode != 200 {
		t.Fatalf("zip: %d %s", resp.StatusCode, body)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if _, ok := files["proctornode-agent/manifest.json"]; !ok {
		t.Errorf("zip lacks the manifest: %v", files)
	}
	if _, ok := files["proctornode-agent/src/background.js"]; !ok {
		t.Errorf("zip lacks src/: %v", files)
	}
	if cfg := files["proctornode-agent/config.json"]; !strings.Contains(cfg, `"server_url": "`+plain.URL+`"`) {
		t.Errorf("config.json = %q, want server_url %s", cfg, plain.URL)
	}

	// The same files as one JSON document, for the extension's one-click update page.
	resp, body = get("/install/chromebook.json")
	if resp.StatusCode != 200 {
		t.Fatalf("json: %d %s", resp.StatusCode, body)
	}
	var bundle chromebookUpdate
	if err := json.Unmarshal(body, &bundle); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if got := string(bundle.Files[strings.TrimPrefix(name, "proctornode-agent/")]); got != content {
			t.Errorf("json %s = %q, zip has %q", name, got, content)
		}
	}
	if len(bundle.Files) != len(files) {
		t.Errorf("json has %d files, zip %d", len(bundle.Files), len(files))
	}

	// Agents register over plain HTTP, also from a chrome-extension:// origin.
	req, _ := http.NewRequest("POST", plain.URL+"/api/agent/register", strings.NewReader(`{"machine_id":"cros-1","hostname":"cb-1","os":"chromeos","agent_type":"chromeos"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 200 {
		t.Fatalf("register over plain HTTP: %d", r2.StatusCode)
	}

	// The operator UI and API are never served over plain HTTP.
	for _, p := range []string{"/", "/api/devices", "/api/login", "/install/linux.sh"} {
		if resp, _ := get(p); resp.StatusCode != http.StatusTemporaryRedirect {
			t.Errorf("%s over plain HTTP: %d, want redirect", p, resp.StatusCode)
		}
	}
}

func TestChromebookURL(t *testing.T) {
	i := Info{URLs: []string{"https://localhost:8443", "https://10.0.0.5:8443"}, PlainPort: 8080}
	if got := i.chromebookURL(); got != "http://10.0.0.5:8080/chromebook" {
		t.Errorf("chromebookURL = %q", got)
	}
	i.PlainPort = 0
	if got := i.chromebookURL(); got != "" {
		t.Errorf("no plain listener: %q", got)
	}
}
