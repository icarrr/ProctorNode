package auth

import (
	"sync"
	"time"
)

// Throttle limits failed logins per client IP: after Max failures within
// Window, that IP is refused for Lockout.
//
// It is deliberately per IP, not per username: in an exam room a per-user
// lockout would let any student lock the operator out of "admin" by typing
// wrong passwords on purpose.
type Throttle struct {
	Max     int
	Window  time.Duration
	Lockout time.Duration
	Now     func() time.Time

	mu sync.Mutex
	m  map[string]*throttleEntry
}

type throttleEntry struct {
	fails []time.Time
	until time.Time
}

// NewThrottle returns the default policy: 5 failures in 5 minutes → 5 minutes locked.
func NewThrottle() *Throttle {
	return &Throttle{Max: 5, Window: 5 * time.Minute, Lockout: 5 * time.Minute, Now: time.Now, m: map[string]*throttleEntry{}}
}

// Allowed reports whether ip may try to log in, and if not, for how long it is locked.
func (t *Throttle) Allowed(ip string) (bool, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[ip]
	if e == nil {
		return true, 0
	}
	if wait := e.until.Sub(t.Now()); wait > 0 {
		return false, wait
	}
	return true, 0
}

// Fail records a failed attempt and reports whether ip just became locked.
func (t *Throttle) Fail(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.Now()
	if t.m == nil {
		t.m = map[string]*throttleEntry{}
	}
	if len(t.m) > 10000 {
		t.prune(now)
	}
	e := t.m[ip]
	if e == nil {
		e = &throttleEntry{}
		t.m[ip] = e
	}
	recent := e.fails[:0]
	for _, f := range e.fails {
		if now.Sub(f) < t.Window {
			recent = append(recent, f)
		}
	}
	e.fails = append(recent, now)
	if len(e.fails) >= t.Max {
		e.until = now.Add(t.Lockout)
		e.fails = nil
		return true
	}
	return false
}

// Success clears an IP's failures.
func (t *Throttle) Success(ip string) {
	t.mu.Lock()
	delete(t.m, ip)
	t.mu.Unlock()
}

// prune drops entries with no recent failures and no active lockout. Caller holds mu.
func (t *Throttle) prune(now time.Time) {
	for k, e := range t.m {
		if now.After(e.until) && (len(e.fails) == 0 || now.Sub(e.fails[len(e.fails)-1]) > t.Window) {
			delete(t.m, k)
		}
	}
}
