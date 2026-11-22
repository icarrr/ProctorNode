package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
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
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/tlspin"
)

// One-line agent setup: a client runs a pasted command that pins the
// console's certificate and fetches /install/{token}.sh or .ps1. The script
// downloads the agent binary from /install/agent/{os}-{arch}, checks its
// SHA-256 (embedded in the script) and installs the service with the
// existing --server/--enroll-token/--fingerprint flags.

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
	Server, Token, Fingerprint, FingerprintHex, Pin string
	Hashes                                          map[string]string // arch → sha256 hex, for this OS
}

func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	token, ext, ok := strings.Cut(name, ".")
	if !ok || (ext != "sh" && ext != "ps1") || token == "" {
		http.NotFound(w, r)
		return
	}
	label, err := s.Auth.CheckEnrollmentToken(r.Context(), token)
	if errors.Is(err, auth.ErrInvalidToken) {
		http.Error(w, "unknown, expired or revoked enrollment token\n", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "internal error\n", http.StatusInternalServerError)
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
	goos, tmpl := "linux", "install.sh.tmpl"
	if ext == "ps1" {
		goos, tmpl = "windows", "install.ps1.tmpl"
	}
	data := installData{
		Server: scheme + "://" + r.Host, Token: token,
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
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionInstallScript, label,
		fmt.Sprintf("os=%s ip=%s", goos, clientIP(r)), "")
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
}

// BuildSetupCommands returns the setup one-liners for a console reachable at
// baseURL. With a fingerprint, the download is pinned to the console's
// certificate: curl checks the public key (pin), PowerShell the cert hash.
func BuildSetupCommands(baseURL, token, fingerprint, pin string) SetupCommands {
	base := strings.TrimRight(baseURL, "/") + "/install/" + token
	c := SetupCommands{URL: baseURL}
	if fingerprint == "" || pin == "" {
		c.Linux = fmt.Sprintf("curl -fsS %s.sh | sudo sh", base)
		c.Windows = fmt.Sprintf("iex (iwr -useb %s.ps1).Content", base)
		return c
	}
	c.Linux = fmt.Sprintf("curl -fsSk --pinnedpubkey 'sha256//%s' %s.sh | sudo sh", pin, base)
	c.Windows = "[Net.ServicePointManager]::SecurityProtocol='Tls12';" +
		"[Net.ServicePointManager]::ServerCertificateValidationCallback={[BitConverter]::ToString(" +
		"[Security.Cryptography.SHA256]::Create().ComputeHash($args[1].GetRawCertData())) -replace '-' -eq '" +
		tlspin.Hex(fingerprint) + "'};" +
		fmt.Sprintf("iex (iwr -useb %s.ps1).Content", base)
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
