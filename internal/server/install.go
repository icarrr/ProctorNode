package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
var AgentPlatforms = []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"}

// AgentBinaryName is the file name `make dist` gives an agent build.
func AgentBinaryName(platform string) string {
	if strings.HasPrefix(platform, "windows-") {
		return "proctornode-agent-" + platform + ".exe"
	}
	return "proctornode-agent-" + platform
}

// validHost keeps the Host header safe to place inside a quoted script string.
var validHost = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]+)?$|^\[[0-9A-Fa-f:.]+\](:[0-9]+)?$`)

type installData struct {
	Server, Fingerprint, FingerprintHex, Pin string
	Hashes                                   map[string]string // arch → sha256 hex, for this OS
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
		Hashes: map[string]string{},
	}
	if data.Fingerprint != "" {
		data.FingerprintHex = tlspin.Hex(data.Fingerprint)
	}
	for _, p := range AgentPlatforms {
		if arch, ok := strings.CutPrefix(p, goos+"-"); ok {
			if sum, err := s.agentHash(p); err == nil {
				data.Hashes[arch] = sum
			}
		}
	}
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionInstallScript, goos,
		"ip="+clientIP(r), "")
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
}

// BuildSetupCommands returns the setup one-liners for a console reachable at
// baseURL. With a fingerprint, the download is pinned to the console's
// certificate: curl checks the public key (pin), PowerShell the cert hash.
func BuildSetupCommands(baseURL, fingerprint, pin string) SetupCommands {
	base := strings.TrimRight(baseURL, "/") + "/install/"
	c := SetupCommands{URL: baseURL}
	if fingerprint == "" || pin == "" {
		c.Linux = fmt.Sprintf("curl -fsS %slinux.sh | sudo sh", base)
		c.Windows = fmt.Sprintf("iex (iwr -useb %swindows.ps1).Content", base)
		return c
	}
	c.Linux = fmt.Sprintf("curl -fsSk --pinnedpubkey 'sha256//%s' %slinux.sh | sudo sh", pin, base)
	c.Windows = "[Net.ServicePointManager]::SecurityProtocol='Tls12';" +
		"[Net.ServicePointManager]::ServerCertificateValidationCallback={[BitConverter]::ToString(" +
		"[Security.Cryptography.SHA256]::Create().ComputeHash($args[1].GetRawCertData())) -replace '-' -eq '" +
		tlspin.Hex(fingerprint) + "'};" +
		fmt.Sprintf("iex (iwr -useb %swindows.ps1).Content", base)
	return c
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
