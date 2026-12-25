package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/icarrr/proctornode/internal/platform"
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

type fakeWeb struct {
	mu           sync.Mutex
	block, allow []string
	err          error
	path         string // when set, holds "blocked" or "free" for the helper process to read
}

func (f *fakeWeb) Set(block, allow []string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	changed := !slices.Equal(f.block, block) || !slices.Equal(f.allow, allow)
	f.block, f.allow = block, allow
	if f.path != "" {
		s := "free"
		if len(block) > 0 {
			s = "blocked"
		}
		os.WriteFile(f.path, []byte(s), 0o644)
	}
	return changed, f.err
}

func (f *fakeWeb) blocking() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.block) > 0 }

var webExam = protocol.Policy{ExamID: 7, Active: true, Mode: protocol.PolicyAllowlist, URLs: []string{"*.ut.ac.id"}}

func TestPolicySetAppliesAndClearsWebsites(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	store.Save(State{ServerURL: "https://10.0.0.5:8443"})
	web := &fakeWeb{}
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), WebPolicy: web}
	set := func(p protocol.Policy) *protocol.Result {
		b, _ := json.Marshal(p)
		r := a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionPolicySet, Params: b})
		return &r
	}
	if r := set(webExam); !r.OK || !web.blocking() || !slices.Equal(web.allow, []string{"ut.ac.id", "10.0.0.5"}) {
		t.Fatalf("not applied: %+v block=%q allow=%q", r, web.block, web.allow)
	}
	if r := set(protocol.Policy{}); !r.OK || web.blocking() || len(web.allow) != 0 {
		t.Fatalf("not cleared: %+v block=%q allow=%q", r, web.block, web.allow)
	}
	web.err = errors.New("access denied")
	if r := set(webExam); r.OK {
		t.Fatal("policy confirmed although the websites could not be blocked")
	}
}

func TestWebsitesReappliedAtStartAndClearedAtStop(t *testing.T) {
	c := newConsole(t)
	web := &fakeWeb{}
	_, stop := runAgent(t, State{ServerURL: c.ts.URL, Policy: webExam}, func(a *Agent) { a.WebPolicy = web })
	waitFor(t, "websites blocked after start", web.blocking)
	stop()
	waitFor(t, "websites free after stop", func() bool { return !web.blocking() })
}

// A device removed in the console gets no more policies, so it must not stay blocked.
func TestRemovedDeviceFreesWebsites(t *testing.T) {
	c := newConsole(t)
	web := &fakeWeb{}
	store, _ := runAgent(t, State{ServerURL: c.ts.URL, DeviceID: "dev_gone", DeviceToken: "old", Policy: webExam},
		func(a *Agent) { a.WebPolicy = web })
	waitFor(t, "policy dropped with the credentials", func() bool {
		st, _ := store.Load()
		return st.DeviceID != "dev_gone" && st.Policy.ExamID == 0 && !web.blocking()
	})
}

func TestBlockedSitesBecomeViolations(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	store.Save(State{Policy: webExam})
	var log bytes.Buffer
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(&log, nil)), WebPolicy: &fakeWeb{}}
	a.pm = &policyMonitor{a: a}

	a.pm.setSites([]string{"elearning.ut.ac.id", "www.google.com"})
	a.pm.setSites([]string{"www.google.com", "elearning.ut.ac.id"}) // still open: no second alert
	if v := a.pm.violations(); !slices.Equal(v, []string{"www.google.com"}) {
		t.Fatalf("violations = %q", v)
	}
	if n := strings.Count(log.String(), "exam policy violation"); n != 1 {
		t.Fatalf("%d alerts, want 1:\n%s", n, log.String())
	}
	// Allowing the site clears it without a new report from the helper.
	store.Update(func(s *State) { s.Policy.URLs = append(s.Policy.URLs, "www.google.com") })
	a.pm.check(context.Background())
	for _, v := range a.pm.violations() {
		if v == "www.google.com" {
			t.Fatal("still violating after the site was allowed")
		}
	}
}

// Open browsers must be told about every change, and after a stop they must be
// told once the rules are gone, while the helper is still there to do it.
func TestOpenBrowsersReloadWebsiteRules(t *testing.T) {
	c := newConsole(t)
	path := filepath.Join(t.TempDir(), "overlay")
	web := &fakeWeb{path: path + ".web"}
	var a *Agent
	_, stop := runAgent(t, State{ServerURL: c.ts.URL, Policy: webExam}, func(ag *Agent) {
		a = ag
		ag.WebPolicy = web
		ag.FindSession = func() (platform.Session, bool, error) {
			return platform.Session{Kind: platform.SessionWindows, ID: "1", User: "student"}, true, nil
		}
		ag.StartHelper = func(platform.Session) (platform.HelperProc, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "PN_FAKE_HELPER=1", "PN_FAKE_STATE="+path)
			return platform.StartExec(cmd)
		}
	})
	expect := func(what string, want ...string) {
		t.Helper()
		waitFor(t, what, func() bool {
			b, _ := os.ReadFile(path + ".refresh")
			return slices.Equal(strings.Fields(string(b)), want)
		})
	}
	expect("reload when the helper starts", "blocked")
	a.setPolicy(webExam) // sent again, as when the operator saves the rules
	expect("reload on a repeated policy", "blocked", "blocked")
	a.setPolicy(protocol.Policy{})
	expect("reload when the exam ends", "blocked", "blocked", "free")
	a.setPolicy(protocol.Policy{}) // nothing to reload
	a.setPolicy(webExam)
	expect("no reload without rules or changes", "blocked", "blocked", "free", "blocked")
	stop()
	expect("reload after the agent stops", "blocked", "blocked", "free", "blocked", "free")
}
