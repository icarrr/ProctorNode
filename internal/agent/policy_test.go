package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icarrr/proctornode/internal/protocol"
)

// The test binary itself is a real running process: a blocklist entry
// matching its name must produce a violation.
func TestPolicyMonitorFindsRealProcess(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	m := &policyMonitor{a: a}
	a.pm = m
	self := filepath.Base(os.Args[0])
	pattern := strings.TrimSuffix(self, ".exe") + "*"

	// Inactive policy (exam Ready): nothing is reported.
	a.setPolicy(protocol.Policy{ExamID: 7, Active: false, Mode: protocol.PolicyBlocklist, Apps: []string{pattern}})
	m.check(context.Background())
	if v := m.violations(); len(v) != 0 {
		t.Fatalf("inactive policy reported %v", v)
	}

	// Running: the own process is found.
	a.setPolicy(protocol.Policy{ExamID: 7, Active: true, Mode: protocol.PolicyBlocklist, Apps: []string{pattern}})
	m.check(context.Background())
	found := false
	for _, name := range m.violations() {
		if strings.HasPrefix(strings.ToLower(name), strings.ToLower(strings.TrimSuffix(self, ".exe"))[:min(10, len(self))]) {
			found = true
		}
	}
	if !found {
		t.Fatalf("own process %q not reported; got %v", self, m.violations())
	}
	if tel := a.telemetry(); len(tel.Violations) == 0 {
		t.Fatal("violations missing from telemetry")
	}

	// Cleared policy: nothing.
	a.setPolicy(protocol.Policy{})
	m.check(context.Background())
	if v := m.violations(); len(v) != 0 {
		t.Fatalf("cleared policy still reports %v", v)
	}
	if st, _ := store.Load(); st.Policy.ExamID != 0 {
		t.Fatal("policy not persisted")
	}
}
