package agent

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/policy"
	"github.com/icarrr/proctornode/internal/protocol"
)

const policyEvery = 5 * time.Second

// policyMonitor evaluates the exam policy against running processes and
// reports new violations to the console (PRD §15).
type policyMonitor struct {
	a       *Agent
	mu      sync.Mutex
	tracker policy.Tracker
	current []string // apps currently violating, for telemetry
	sites   []string // websites currently violating
	examID  int64

	siteMu      sync.Mutex
	siteTracker policy.Tracker
	siteExam    int64
	hosts       []string // blocked pages open now, from the session helper
}

func (m *policyMonitor) run(ctx context.Context) {
	t := time.NewTicker(policyEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.check(ctx)
		}
	}
}

func (m *policyMonitor) check(ctx context.Context) {
	m.siteMu.Lock()
	m.checkSites() // the rules may have changed
	m.siteMu.Unlock()
	st, err := m.a.Store.Load()
	if err != nil {
		return
	}
	p := st.Policy
	m.mu.Lock()
	if p.ExamID != m.examID {
		m.examID = p.ExamID
		m.tracker.Reset()
	}
	m.mu.Unlock()
	if p.ExamID == 0 || !p.Active {
		m.setCurrent(nil)
		return
	}
	procs, err := listProcesses(ctx, 0) // names and owners only; no CPU sampling
	if err != nil {
		return
	}
	user := ""
	if m.a.sup != nil {
		user = m.a.sup.Status().User
	}
	found := policy.Evaluate(p, procs, user)
	names := make([]string, len(found))
	for i, v := range found {
		names[i] = v.Name
	}
	m.setCurrent(names)

	m.mu.Lock()
	fresh := m.tracker.Update(found)
	m.mu.Unlock()
	m.report(fresh)
}

// setSites takes the hosts of blocked pages the session helper sees now.
func (m *policyMonitor) setSites(hosts []string) {
	m.siteMu.Lock()
	defer m.siteMu.Unlock()
	m.hosts = hosts
	m.checkSites()
}

// checkSites judges the last reported hosts by the current policy. It has its
// own tracker and lock: a slow process scan must not undo a newer site report.
// Call with siteMu held.
func (m *policyMonitor) checkSites() {
	st, err := m.a.Store.Load()
	if err != nil {
		return
	}
	if st.Policy.ExamID != m.siteExam {
		m.siteExam = st.Policy.ExamID
		m.siteTracker.Reset()
	}
	found := policy.EvaluateSites(st.Policy, m.hosts, serverHost(st))
	names := make([]string, len(found))
	for i, v := range found {
		names[i] = v.Name
	}
	m.mu.Lock()
	m.sites = names
	m.mu.Unlock()
	m.report(m.siteTracker.Update(found))
}

func (m *policyMonitor) report(fresh []protocol.Violation) {
	for _, v := range fresh {
		m.a.Log.Warn("exam policy violation", "name", v.Name, "kind", v.Kind)
		m.a.emit(protocol.EventPolicyViolation, v)
	}
}

func (m *policyMonitor) setCurrent(names []string) {
	m.mu.Lock()
	m.current = names
	m.mu.Unlock()
}

func (m *policyMonitor) violations() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Concat(m.current, m.sites)
}

// setPolicy stores a policy from the console; it survives agent restarts.
func (a *Agent) setPolicy(p protocol.Policy) error {
	_, err := a.Store.Update(func(st *State) { st.Policy = p })
	if err == nil && a.pm != nil {
		go a.pm.check(context.Background()) // evaluate now, not in 5 s
	}
	if err != nil {
		return err
	}
	return a.syncWebPolicy()
}

func (a *Agent) webPolicy() platform.WebPolicy {
	if a.WebPolicy != nil {
		return a.WebPolicy
	}
	return platform.SystemWebPolicy()
}

// syncWebPolicy makes the browsers' website filters match the stored policy.
func (a *Agent) syncWebPolicy() error {
	a.webMu.Lock() // load and set together, so the newest policy wins
	defer a.webMu.Unlock()
	st, err := a.Store.Load()
	if err != nil {
		return err
	}
	block, allow, skipped := policy.WebFilters(st.Policy, serverHost(st))
	if len(skipped) > 0 {
		a.Log.Warn("website patterns not supported on this device", "patterns", skipped)
	}
	if a.sup != nil {
		a.sup.Send(helperipc.TWatchSites, helperipc.WatchSites{On: len(block) > 0}) // no helper yet: its hello handler sends it
	}
	return a.setWebFilters(block, allow)
}

// setWebFilters stores the filters and makes open browsers reload them. Also
// when active filters did not change, so saving the rules again is a retry.
func (a *Agent) setWebFilters(block, allow []string) error {
	changed, err := a.webPolicy().Set(block, allow)
	if a.sup != nil && (changed || len(block) > 0) {
		a.sup.Send(helperipc.TRefreshSites, nil) // no helper yet: its hello handler sends it
	}
	if err != nil {
		a.Log.Error("apply website rules", "err", err)
		return fmt.Errorf("apply website rules: %w", err)
	}
	return nil
}

func serverHost(st State) string {
	u, err := url.Parse(st.ServerURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
