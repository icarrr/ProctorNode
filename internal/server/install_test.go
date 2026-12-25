package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/icarrr/proctornode/internal/device"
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
	if strings.Contains(sh, "uninstall") {
		t.Error("sh script upgrades with uninstall, which asks for the stop code")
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
	// PowerShell 2.0 (Windows 7) can't run these.
	for _, bad := range []string{"Invoke-WebRequest", "Get-FileHash", "*>", "::Tls12", "uninstall"} {
		if strings.Contains(ps, bad) {
			t.Errorf("ps1 script uses %q, which Windows PowerShell 2.0 lacks", bad)
		}
	}

	// A windows7 build lands in $LegacyHashes, not $Hashes.
	legacy := []byte("fake win7 agent")
	os.WriteFile(filepath.Join(dir, "proctornode-agent-windows7-386.exe"), legacy, 0o755)
	lsum := sha256.Sum256(legacy)
	_, ps = h.get("/install/windows.ps1")
	if !strings.Contains(ps, "$LegacyHashes = @{ '386' = '"+hex.EncodeToString(lsum[:])+"'; }") || strings.Contains(ps, "$Hashes = @{ '386'") {
		t.Errorf("ps1 legacy hashes wrong:\n%s", ps)
	}
	if code, _ := h.get("/install/agent/windows7-386"); code != 200 {
		t.Errorf("windows7 binary download: %d", code)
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
	// Must also run on Windows PowerShell 2.0 (Windows 7): no Tls12 name, no iwr.
	if !strings.Contains(c.Windows, "-eq 'ABCD'") ||
		!strings.HasPrefix(c.Windows, "[Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]3072;") ||
		!strings.HasSuffix(c.Windows, "iex (New-Object Net.WebClient).DownloadString('https://10.0.0.5:8443/install/windows.ps1')") ||
		strings.Contains(c.Windows, "Tls12") || strings.Contains(c.Windows, "iwr") {
		t.Errorf("windows: %s", c.Windows)
	}
	plain := BuildSetupCommands("http://10.0.0.5:8080", "", "")
	if plain.Linux != "curl -fsS http://10.0.0.5:8080/install/linux.sh | sudo sh" {
		t.Errorf("plain linux: %s", plain.Linux)
	}
	if strings.Contains(plain.Windows, "iwr") {
		t.Errorf("plain windows: %s", plain.Windows)
	}
}

func TestBuildWindows7Command(t *testing.T) {
	c := BuildWindows7Command("http://10.0.0.5:8080", "https://10.0.0.5:8443/", "AB:CD",
		map[string]string{"amd64": "aa11", "386": "bb22"})
	for _, want := range []string{
		"'amd64'='AA11';'386'='BB22'",
		`DownloadFile("http://10.0.0.5:8080/install/agent/windows7-$a",$t)`,
		"install --server 'https://10.0.0.5:8443' --fingerprint 'AB:CD'}",
		"checksum mismatch",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("windows7 line lacks %q:\n%s", want, c)
		}
	}
	// No .NET TLS at all: that is what fails on Windows 7 without the 2016 update.
	for _, bad := range []string{"3072", "Tls12", "SecurityProtocol", "iwr", "Invoke-WebRequest", "Get-FileHash", "uninstall"} {
		if strings.Contains(c, bad) {
			t.Errorf("windows7 line uses %q", bad)
		}
	}
	if BuildWindows7Command("", "https://x:8443", "", map[string]string{"386": "aa"}) != "" ||
		BuildWindows7Command("http://x:8080", "https://x:8443", "", nil) != "" {
		t.Error("windows7 line without a plain listener or builds")
	}
	if c := BuildWindows7Command("http://x:8080", "https://x:8443", "", map[string]string{"386": "aa"}); strings.Contains(c, "--fingerprint") || strings.Contains(c, "'amd64'=") {
		t.Errorf("unpinned/386-only line: %s", c)
	}
}

func TestAgentPlatformLegacyWindows(t *testing.T) {
	for _, c := range []struct{ os, ver, arch, want string }{
		{"windows", "Microsoft Windows 7 Professional Service Pack 1 6.1.7601.0 Build 7601.0", "amd64", "windows7-amd64"},
		{"windows", "Microsoft Windows 7 Ultimate Service Pack 1 6.1.7601.0 Build 7601.0", "386", "windows7-386"},
		{"windows", "Microsoft Windows 8.1 Pro 6.3.9600.0 Build 9600.0", "amd64", "windows7-amd64"},
		{"windows", "Microsoft Windows 11 Pro 10.0.22631.4317 Build 22631.4317", "amd64", "windows-amd64"},
		{"windows", "", "amd64", "windows-amd64"},
		{"windows", "Microsoft Windows 10 Pro 10.0.19045.0 Build 19045.0", "386", ""}, // no 32-bit Windows 10 build
		{"linux", "ubuntu 6.1.0", "amd64", "linux-amd64"},
	} {
		d := device.Device{AgentType: "native", OS: c.os, OSVersion: c.ver, Arch: c.arch}
		if got := agentPlatform(d); got != c.want {
			t.Errorf("%s %q %s: got %q, want %q", c.os, c.ver, c.arch, got, c.want)
		}
	}
	if AgentBinaryName("windows7-386") != "proctornode-agent-windows7-386.exe" {
		t.Error("windows7 build needs .exe")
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

	h.srv.Info.Fingerprint = "AA:BB:CC"
	resp, id := get("/api/agent/identity")
	if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(string(id), `"fingerprint":"`+h.srv.Info.Fingerprint+`"`) || !strings.Contains(string(id), `"service":"proctornode-console"`) {
		t.Fatalf("identity: %d %s", resp.StatusCode, id)
	}

	resp, page := get("/chromebook")
	if resp.StatusCode != 200 || !strings.Contains(string(page), `href="/install/chromebook.zip"`) || !strings.Contains(string(page), plain.URL) {
		t.Fatalf("setup page: %d %s", resp.StatusCode, page)
	}

	for _, p := range []string{"/browser", "/chrome"} {
		if resp, alias := get(p); resp.StatusCode != 200 || string(alias) != string(page) {
			t.Errorf("%s alias: %d", p, resp.StatusCode)
		}
	}
	if !strings.Contains(string(page), "edge://extensions") {
		t.Error("setup page lacks the desktop Chrome/Edge steps")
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

	// Windows 7 setup: only the windows7 agents are on the plain listener.
	dir := t.TempDir()
	for _, n := range []string{"windows7-386.exe", "windows-amd64.exe", "linux-amd64"} {
		os.WriteFile(filepath.Join(dir, "proctornode-agent-"+n), []byte(n), 0o755)
	}
	h.srv.AgentsDir = dir
	if resp, b := get("/install/agent/windows7-386"); resp.StatusCode != 200 || string(b) != "windows7-386.exe" {
		t.Errorf("plain windows7 agent: %d %q", resp.StatusCode, b)
	}
	for _, p := range []string{"/install/agent/windows-amd64", "/install/agent/linux-amd64", "/install/windows.ps1"} {
		if resp, _ := get(p); resp.StatusCode == 200 {
			t.Errorf("plain %s served; only windows7 agents belong on HTTP", p)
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

// The console's IP can change while it runs: setup commands must follow it.
func TestSetupCommandsFollowConsoleAddress(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.srv.ExtensionFS = fstest.MapFS{}
	h.srv.Info.PlainPort = 8080
	h.srv.Info.URLs = []string{"https://localhost:8443"} // no network at start
	for _, ip := range []string{"10.0.0.5", "192.168.7.9"} {
		h.srv.LiveURLs = func() []string { return []string{"https://localhost:8443", "https://" + ip + ":8443"} }
		var info Info
		if code := h.do("GET", "/api/server-info", nil, &info); code != 200 || info.Setup == nil {
			t.Fatalf("server-info: %d %+v", code, info)
		}
		for _, got := range []string{strings.Join(info.URLs, " "), info.Setup.URL, info.Setup.Windows, info.Setup.Linux, info.Setup.Chromebook} {
			if !strings.Contains(got, ip) {
				t.Errorf("%q lacks the current address %s", got, ip)
			}
		}
		if _, page := h.get("/"); !strings.Contains(page, "http://"+ip+":8080/chromebook") {
			t.Errorf("landing page lacks the current Chromebook address %s", ip)
		}
	}
}

func TestBrowserAgentTypes(t *testing.T) {
	for typ, want := range map[string]bool{"browser": true, "chromeos": true, "native": false, "": false} {
		if got := browserAgent(device.Device{AgentType: typ}); got != want {
			t.Errorf("browserAgent(%q) = %v", typ, got)
		}
	}
	// A browser agent on Windows must never be offered the native .exe.
	if p := agentPlatform(device.Device{AgentType: "browser", OS: "windows", Arch: "amd64"}); p != "" {
		t.Errorf("browser agent got native platform %q", p)
	}
}
