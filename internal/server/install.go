package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/tlspin"
)

// One-line agent setup: a client runs a pasted command that pins the
// console's certificate and fetches /install/linux.sh or /install/windows.ps1.
// No token is needed: enrollment is open and every new device waits as
// pending until an operator approves it. The script downloads the agent
// binary from /install/agent/{os}-{arch}, checks its SHA-256 (embedded in the
// script) and installs the service with --server/--fingerprint.

//go:embed installscripts/*.tmpl
var installFS embed.FS

var installTmpl = template.Must(template.ParseFS(installFS, "installscripts/*.tmpl"))

// AgentPlatforms are the agent builds the setup scripts can install.
// windows7-* are built with the patched XTLS/go-win7 toolchain for Windows 7
// SP1 and 8.1 (official Go stopped running there in 1.21); see docs/MEMORY.md.
var AgentPlatforms = []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64",
	"windows7-amd64", "windows7-386"}

// legacyWindowsVersion matches the NT 6.x kernel in an agent's os_version, e.g.
// "Microsoft Windows 7 Professional 6.1.7601 Build 7601" (6.1 = 7, 6.2 = 8,
// 6.3 = 8.1). Windows 10 and 11 report 10.0.
var legacyWindowsVersion = regexp.MustCompile(`(^|\s)6\.[0-3]\.\d+`)

// legacyWindows reports whether a Windows device needs the windows7-* build.
func legacyWindows(osVersion string) bool { return legacyWindowsVersion.MatchString(osVersion) }

// AgentBinaryName is the file name `make dist` gives an agent build.
func AgentBinaryName(platform string) string {
	if strings.HasPrefix(platform, "windows") {
		return "proctornode-agent-" + platform + ".exe"
	}
	return "proctornode-agent-" + platform
}

// validHost keeps the Host header safe to place inside a quoted script string.
var validHost = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]+)?$|^\[[0-9A-Fa-f:.]+\](:[0-9]+)?$`)

type installData struct {
	Server, Fingerprint, FingerprintHex, Pin string
	Hashes                                   map[string]string // arch → sha256 hex, for this OS
	LegacyHashes                             map[string]string // arch → sha256 hex of windows7-* builds
}

func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	var goos, tmpl string
	switch r.PathValue("file") {
	case "linux.sh":
		goos, tmpl = "linux", "install.sh.tmpl"
	case "windows.ps1":
		goos, tmpl = "windows", "install.ps1.tmpl"
	default:
		http.NotFound(w, r)
		return
	}
	if !validHost.MatchString(r.Host) {
		http.Error(w, "invalid Host header\n", http.StatusBadRequest)
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	data := installData{
		Server:      scheme + "://" + r.Host,
		Fingerprint: s.Info.Fingerprint, Pin: s.Info.SPKIPin,
		Hashes: map[string]string{}, LegacyHashes: map[string]string{},
	}
	if s.isPublic(r) {
		data.Server, data.Fingerprint, data.Pin = s.Info.PublicURL, tlspin.PublicCA, ""
	} else if data.Fingerprint != "" {
		data.FingerprintHex = tlspin.Hex(data.Fingerprint)
	}
	for _, p := range AgentPlatforms {
		if arch, ok := strings.CutPrefix(p, goos+"-"); ok {
			if sum, err := s.agentHash(p); err == nil {
				data.Hashes[arch] = sum
			}
		} else if arch, ok := strings.CutPrefix(p, goos+"7-"); ok {
			if sum, err := s.agentHash(p); err == nil {
				data.LegacyHashes[arch] = sum
			}
		}
	}
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionInstallScript, goos,
		"ip="+s.clientIP(r), "")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := installTmpl.ExecuteTemplate(w, tmpl, data); err != nil {
		s.Log.Error("render install script", "err", err)
	}
}

func (s *Server) handleInstallAgent(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("platform")
	known := false
	for _, a := range AgentPlatforms {
		known = known || a == p
	}
	if !known {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(s.AgentsDir, AgentBinaryName(p))
	if _, err := os.Stat(path); err != nil {
		http.Error(w, fmt.Sprintf("agent binary %s is not available on the console\n", AgentBinaryName(p)), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

// installPlatforms lists the agent builds present in AgentsDir.
func (s *Server) installPlatforms() []string {
	out := []string{}
	for _, p := range AgentPlatforms {
		if s.AgentsDir == "" {
			break
		}
		if st, err := os.Stat(filepath.Join(s.AgentsDir, AgentBinaryName(p))); err == nil && st.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}

type hashEntry struct {
	size int64
	mod  time.Time
	sum  string
}

// agentHashes caches binary checksums by size and mtime, so a script fetch
// for a whole room does not re-hash tens of megabytes each time.
type agentHashes struct {
	mu sync.Mutex
	m  map[string]hashEntry
}

func (s *Server) agentHash(platform string) (string, error) {
	if s.AgentsDir == "" {
		return "", os.ErrNotExist
	}
	path := filepath.Join(s.AgentsDir, AgentBinaryName(platform))
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", os.ErrNotExist
	}
	s.hashes.mu.Lock()
	defer s.hashes.mu.Unlock()
	if e, ok := s.hashes.m[path]; ok && e.size == st.Size() && e.mod.Equal(st.ModTime()) {
		return e.sum, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	s.hashes.m[path] = hashEntry{size: st.Size(), mod: st.ModTime(), sum: sum}
	return sum, nil
}

// SetupCommands are the one-liners an operator pastes on a client.
type SetupCommands struct {
	URL     string `json:"url"`     // console address the commands point at
	Linux   string `json:"linux"`   // run as root (pipes into sudo sh)
	Windows string `json:"windows"` // run in an elevated Windows PowerShell
	// Chromebook is the setup page to open on an unmanaged Chromebook ("" = unavailable).
	Chromebook string `json:"chromebook,omitempty"`
	// Windows7 installs the windows7-* agent without .NET TLS ("" = unavailable); see BuildWindows7Command.
	Windows7 string `json:"windows7,omitempty"`
}

// BuildSetupCommands returns the setup one-liners for a console reachable at
// baseURL. With a fingerprint, the download is pinned to the console's
// certificate: curl checks the public key (pin), PowerShell the cert hash.
func BuildSetupCommands(baseURL, fingerprint, pin string) SetupCommands {
	base := strings.TrimRight(baseURL, "/") + "/install/"
	c := SetupCommands{URL: baseURL}
	if fingerprint == "" || pin == "" {
		c.Linux = fmt.Sprintf("curl -fsS %slinux.sh | sudo sh", base)
		c.Windows = psTLS12 + psDownload(base)
		return c
	}
	c.Linux = fmt.Sprintf("curl -fsSk --pinnedpubkey 'sha256//%s' %slinux.sh | sudo sh", pin, base)
	c.Windows = psTLS12 +
		"[Net.ServicePointManager]::ServerCertificateValidationCallback={[BitConverter]::ToString(" +
		"[Security.Cryptography.SHA256]::Create().ComputeHash($args[1].GetRawCertData())) -replace '-' -eq '" +
		tlspin.Hex(fingerprint) + "'};" +
		psDownload(base)
	return c
}

// The Windows one-liner must run on Windows PowerShell 2.0 (Windows 7) as well
// as 5.1: 3072 is TLS 1.2, because .NET 3.5 has no Tls12 enum name, and
// Net.WebClient replaces Invoke-WebRequest (PowerShell 3.0+).
const psTLS12 = "[Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]3072;"

func psDownload(base string) string {
	return fmt.Sprintf("iex (New-Object Net.WebClient).DownloadString('%swindows.ps1')", base)
}

// preferredURL is the console address clients should use: the first LAN
// address, else whatever is listed first (localhost).
func (i Info) preferredURL() string {
	for _, u := range i.URLs {
		if !strings.Contains(u, "://localhost") {
			return u
		}
	}
	if len(i.URLs) > 0 {
		return i.URLs[0]
	}
	return ""
}

// BuildWindows7Command returns the setup line for Windows 7 / 8.1, or "" when
// there is no plain-HTTP listener (plainBase "") or no windows7 build.
//
// Windows 7's PowerShell 2.0 runs on .NET 3.5, which without a 2016 update
// cannot speak TLS 1.2 at all ("possible enumeration values are Ssl3, Tls"),
// and the console accepts nothing older. So this line downloads the agent over
// the plain listener and checks it against the SHA-256 carried in the line
// itself, which the operator copied from the console over HTTPS: tampering on
// the LAN gives a checksum mismatch, not code execution. The installed agent
// then talks HTTPS with Go's own TLS, pinned by --fingerprint.
func BuildWindows7Command(plainBase, httpsURL, fingerprint string, hashes map[string]string) string {
	if plainBase == "" || len(hashes) == 0 {
		return ""
	}
	var sums []string
	for _, arch := range []string{"amd64", "386"} {
		if h := hashes[arch]; h != "" {
			sums = append(sums, fmt.Sprintf("'%s'='%s'", arch, strings.ToUpper(h)))
		}
	}
	if len(sums) == 0 {
		return ""
	}
	install := fmt.Sprintf("& $e install --server '%s'", strings.TrimRight(httpsURL, "/"))
	if fingerprint != "" {
		install += fmt.Sprintf(" --fingerprint '%s'", fingerprint)
	}
	return "& {$ErrorActionPreference='Stop';" +
		"$a='386';if($env:PROCESSOR_ARCHITECTURE -eq 'AMD64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'AMD64'){$a='amd64'};" +
		"$h=@{" + strings.Join(sums, ";") + "};" +
		"if(-not $h[$a]){throw \"ProctorNode: the console has no windows7-$a agent\"};" +
		"$t=Join-Path $env:TEMP 'proctornode-agent-setup.exe';" +
		fmt.Sprintf("(New-Object Net.WebClient).DownloadFile(\"%s/install/agent/windows7-$a\",$t);", strings.TrimRight(plainBase, "/")) +
		"if(([BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash([IO.File]::ReadAllBytes($t))) -replace '-') -ne $h[$a])" +
		"{Remove-Item -Force $t;throw 'ProctorNode: checksum mismatch: download corrupted or tampered with'};" +
		"$p=$env:ProgramW6432;if(-not $p){$p=$env:ProgramFiles};" +
		"$d=Join-Path $p 'ProctorNode';$e=Join-Path $d 'proctornode-agent.exe';" +
		"New-Item -ItemType Directory -Force -Path $d|Out-Null;" +
		"try{Stop-Service -Force proctornode-agent;& sc.exe delete proctornode-agent|Out-Null;Start-Sleep 2}catch{};" +
		"Move-Item -Force $t $e;" + install + "}"
}

// windows7SetupCommand builds the Windows 7 line for the console's preferred
// address, with the windows7 builds present in AgentsDir.
func (s *Server) windows7SetupCommand(httpsURL string) string {
	host := hostOf(httpsURL)
	if s.Info.PlainPort == 0 || host == "" {
		return ""
	}
	hashes := map[string]string{}
	for _, arch := range []string{"amd64", "386"} {
		if sum, err := s.agentHash("windows7-" + arch); err == nil {
			hashes[arch] = sum
		}
	}
	plain := "http://" + net.JoinHostPort(host, strconv.Itoa(s.Info.PlainPort))
	return BuildWindows7Command(plain, httpsURL, s.Info.Fingerprint, hashes)
}
