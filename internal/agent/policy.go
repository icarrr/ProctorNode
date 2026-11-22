package agent

import (
	"context"
	"sync"
	"time"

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
	current []string // names currently violating, for telemetry
	examID  int64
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
	for _, v := range fresh {
		m.a.Log.Warn("exam policy violation", "app", v.Name, "kind", v.Kind)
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
	return append([]string(nil), m.current...)
}

// setPolicy stores a policy from the console; it survives agent restarts.
func (a *Agent) setPolicy(p protocol.Policy) error {
	_, err := a.Store.Update(func(st *State) { st.Policy = p })
	if err == nil && a.pm != nil {
		go a.pm.check(context.Background()) // evaluate now, not in 5 s
	}
	return err
}
