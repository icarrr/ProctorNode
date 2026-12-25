// Package agent implements the client agent: enrollment, the authenticated
// WebSocket to the console, and telemetry (PRD §2.1, §20–22).
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/protocol"
)

// State is persisted as agent.json in the data directory. It holds the
// device secret, so the file is written with 0600 permissions.
type State struct {
	ServerURL   string `json:"server_url,omitempty"`  // https://host:8443; empty = discover
	Fingerprint string `json:"fingerprint,omitempty"` // pinned console certificate
	DeviceID    string `json:"device_id,omitempty"`
	DeviceToken string `json:"device_token,omitempty"`

	// SHA-256 of the device's stop code, kept so it also works while the
	// console is down. Empty: the console never sent one, so none is asked.
	StopHash string `json:"stop_hash,omitempty"`

	// Desired lock state, kept so a reboot or helper restart stays locked.
	Locked      bool   `json:"locked,omitempty"`
	LockMessage string `json:"lock_message,omitempty"`

	// Desired keep-awake state (operator toggle), re-applied at start-up.
	KeepAwake bool `json:"keep_awake,omitempty"`

	// Exam policy pushed by the console (kept across restarts).
	Policy protocol.Policy `json:"policy,omitempty"`
}

// Store reads and writes State atomically.
type Store struct {
	path string
	mu   sync.Mutex
}

func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir %s: %w (run as root/Administrator or pass --data-dir)", dataDir, err)
	}
	return &Store{path: filepath.Join(dataDir, "agent.json")}, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var st State
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("parse %s: %w", s.path, err)
	}
	return st, nil
}

func (s *Store) Save(st State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Update loads, applies fn and saves.
func (s *Store) Update(fn func(*State)) (State, error) {
	st, err := s.Load()
	if err != nil {
		return st, err
	}
	fn(&st)
	return st, s.Save(st)
}

// StopAllowed reports whether code, typed with any case, spaces or dashes, may
// stop this agent.
func (s State) StopAllowed(code string) bool {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\r", "", "\n", "").Replace(code))
	return s.StopHash == "" || auth.TokenMatches(code, s.StopHash)
}
