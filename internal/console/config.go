// Package console wires the operator console: storage layout, configuration,
// TLS, discovery and the HTTP server (PRD §3, §24–26).
package console

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/icarrr/proctornode/internal/discovery"
)

// Config is stored as config.yaml in the data directory.
type Config struct {
	// Listen is the main address (HTTPS, or HTTP when InsecureDev).
	Listen string `yaml:"listen"`
	// RedirectListen serves a plain-HTTP redirect to HTTPS, so the
	// PRD's http://host:8080 still works. Empty disables it.
	RedirectListen string `yaml:"redirect_listen"`
	// InsecureDev serves plain HTTP with no TLS. Development only: device
	// tokens and passwords cross the LAN in clear text.
	InsecureDev bool `yaml:"insecure_dev"`
	// PublicURL is the https:// address of a Cloudflare Tunnel in front of this
	// console. Requests for that host get setup commands without a pin.
	PublicURL string `yaml:"public_url,omitempty"`
	// DiscoveryPort is the UDP port for LAN beacons; 0 disables discovery.
	DiscoveryPort int `yaml:"discovery_port"`
	// LogLevel is "info" (default) or "debug". Logs go to stderr and logs/console.log.
	LogLevel string `yaml:"log_level"`
	// AgentsDir holds the agent binaries (proctornode-agent-<os>-<arch>[.exe])
	// that clients download through the one-line setup. Empty = the directory
	// of the console executable, which matches the release (dist/) layout.
	AgentsDir string `yaml:"agents_dir,omitempty"`
}

// ResolveAgentsDir returns AgentsDir, defaulting to the executable's directory.
func (c Config) ResolveAgentsDir() string {
	if c.AgentsDir != "" {
		return c.AgentsDir
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Dir(exe)
}

// DefaultConfig matches PRD §26 (8443 HTTPS, 8080 HTTP).
func DefaultConfig() Config {
	return Config{
		Listen:         ":8443",
		RedirectListen: ":8080",
		DiscoveryPort:  discovery.DefaultPort,
		LogLevel:       "info",
	}
}

// Paths is the console's on-disk layout (PRD §25).
type Paths struct {
	Root, Config, DB, Files, Logs, Certs, Backups string
}

// DefaultDataDir is the OS application-data directory, e.g.
// ~/Library/Application Support/ProctorNode, %AppData%\ProctorNode,
// ~/.config/ProctorNode.
func DefaultDataDir() string {
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "ProctorNode")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".proctornode")
}

// Layout creates the directory structure under root.
func Layout(root string) (Paths, error) {
	p := Paths{
		Root:    root,
		Config:  filepath.Join(root, "config.yaml"),
		DB:      filepath.Join(root, "proctornode.db"),
		Files:   filepath.Join(root, "files"),
		Logs:    filepath.Join(root, "logs"),
		Certs:   filepath.Join(root, "certificates"),
		Backups: filepath.Join(root, "backups"),
	}
	for _, d := range []string{p.Root, p.Files, p.Logs, p.Certs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return p, fmt.Errorf("create %s: %w", d, err)
		}
	}
	return p, nil
}

var publicURL = regexp.MustCompile(`^https://[A-Za-z0-9.\-]+$`)

// LoadConfig reads config.yaml, writing the defaults on first run.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		out, _ := yaml.Marshal(cfg)
		header := "# ProctorNode console configuration. Restart the console after editing.\n"
		return cfg, os.WriteFile(path, append([]byte(header), out...), 0o600)
	}
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Listen == "" {
		return cfg, fmt.Errorf("%s: listen must not be empty", path)
	}
	if cfg.PublicURL != "" {
		cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
		// The host ends up inside setup scripts, so only plain hostnames pass.
		if !publicURL.MatchString(cfg.PublicURL) {
			return cfg, fmt.Errorf("%s: public_url must look like https://proctor.example.com", path)
		}
	}
	return cfg, nil
}
