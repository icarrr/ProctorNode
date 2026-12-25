package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/policy"
	"github.com/icarrr/proctornode/internal/protocol"
)

// supervisor keeps one session helper running in the active user session,
// restarts it when it dies or the user changes, and re-applies the desired
// lock and screen-capture state every time a helper starts.
type supervisor struct {
	a    *Agent
	poll time.Duration

	findSession func() (platform.Session, bool, error)
	start       func(platform.Session) (platform.HelperProc, error)

	kick chan struct{} // reconcile now (helper exited)

	mu       sync.Mutex
	cur      *helperConn
	session  platform.Session
	hasSess  bool
	caps     helperipc.Caps
	locked   bool
	user     string
	failures int
	retryAt  time.Time
	onFrame  func(helperipc.Frame) // screen frames and info (MVP 3)
	// screen is the desired capture while a console viewer watches (nil =
	// none). Like lock it is desired state, so a helper that starts later
	// (student logs in, helper respawns) starts streaming by itself.
	screen *helperipc.ScreenRequest
}

type helperConn struct {
	proc    platform.HelperProc
	w       *helperipc.Writer
	started time.Time
	done    chan struct{}
}

func newSupervisor(a *Agent) *supervisor {
	s := &supervisor{
		a:           a,
		poll:        5 * time.Second,
		findSession: platform.ActiveSession,
		kick:        make(chan struct{}, 1),
	}
	s.start = func(sess platform.Session) (platform.HelperProc, error) {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return platform.StartHelper(exe, []string{"session-helper"}, sess)
	}
	return s
}

func (s *supervisor) run(ctx context.Context) {
	t := time.NewTicker(s.poll)
	defer t.Stop()
	for {
		s.reconcile()
		select {
		case <-ctx.Done():
			s.mu.Lock()
			hc := s.cur
			s.mu.Unlock()
			if hc != nil {
				s.stop(hc)
			}
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

func (s *supervisor) reconcile() {
	sess, ok, err := s.findSession()
	if err != nil {
		s.a.Log.Debug("session lookup failed", "err", err)
	}
	s.mu.Lock()
	s.hasSess = ok
	cur := s.cur
	same := cur != nil && s.session.Key() == sess.Key()
	if ok && sess.HasDesktop() && same {
		s.mu.Unlock()
		return // healthy
	}
	s.mu.Unlock()

	if cur != nil {
		s.a.Log.Info("session changed; restarting helper", "user", sess.User)
		s.stop(cur)
	}
	if !ok || !sess.HasDesktop() {
		s.setState(func() { s.caps, s.user, s.session = helperipc.Caps{}, sess.User, sess })
		return
	}

	s.mu.Lock()
	if time.Now().Before(s.retryAt) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	proc, err := s.start(sess)
	if err != nil {
		s.a.Log.Warn("cannot start session helper", "user", sess.User, "err", err)
		s.backoff()
		return
	}
	hc := &helperConn{proc: proc, w: helperipc.NewWriter(proc.Stdin()), started: time.Now(), done: make(chan struct{})}
	s.mu.Lock()
	s.cur, s.session = hc, sess
	s.mu.Unlock()
	s.a.Log.Info("session helper started", "user", sess.User, "pid", proc.Pid())
	go s.readLoop(hc)
}

func (s *supervisor) backoff() {
	s.mu.Lock()
	s.failures++
	d := time.Duration(1<<min(s.failures, 6)) * time.Second // 2s … 64s
	s.retryAt = time.Now().Add(d)
	s.mu.Unlock()
}

func (s *supervisor) readLoop(hc *helperConn) {
	r := helperipc.NewReader(hc.proc.Stdout())
	for {
		f, err := r.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.a.Log.Debug("helper pipe closed", "err", err)
			}
			break
		}
		s.handle(hc, f)
	}
	hc.proc.Wait()
	close(hc.done)

	s.mu.Lock()
	wasCurrent := s.cur == hc
	watched := s.screen != nil
	if wasCurrent {
		s.cur = nil
		s.caps, s.locked = helperipc.Caps{}, false
		if time.Since(hc.started) < 10*time.Second {
			s.mu.Unlock()
			s.backoff() // crash loop protection
			s.mu.Lock()
		} else {
			s.failures = 0
		}
	}
	s.mu.Unlock()
	if wasCurrent {
		s.a.Log.Warn("session helper exited; restarting")
		if s.a.pm != nil {
			s.a.pm.setSites(nil)
		}
		if watched { // the frozen last frame must not look live
			s.a.emit(protocol.EventScreenInfo, protocol.ScreenInfo{Error: "Desktop helper restarting (user logged out?)…"})
		}
		s.a.stateChanged()
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
}

func (s *supervisor) handle(hc *helperConn, f helperipc.Frame) {
	switch f.Type {
	case helperipc.THello:
		var h helperipc.Hello
		if f.Decode(&h) != nil {
			return
		}
		s.setState(func() { s.caps, s.user = h.Caps, h.User })
		// Re-apply the desired state: survives helper restarts and reboots.
		if st, err := s.a.Store.Load(); err == nil && h.Caps.Lock {
			hc.w.JSON(helperipc.TLock, helperipc.LockRequest{Locked: st.Locked, Message: st.LockMessage})
		}
		if st, err := s.a.Store.Load(); err == nil && st.KeepAwake {
			hc.w.JSON(helperipc.TKeepAwake, protocol.KeepAwakeParams{On: true})
		}
		if st, err := s.a.Store.Load(); err == nil {
			if block, _, _ := policy.WebFilters(st.Policy, serverHost(st)); len(block) > 0 {
				hc.w.JSON(helperipc.TWatchSites, helperipc.WatchSites{On: true})
				hc.w.JSON(helperipc.TRefreshSites, nil)
			}
		}
		s.mu.Lock()
		screen := s.screen
		s.mu.Unlock()
		if screen != nil && h.Caps.Screen {
			hc.w.JSON(helperipc.TScreenStart, *screen)
		}
	case helperipc.TLockState:
		var ls helperipc.LockState
		if f.Decode(&ls) != nil {
			return
		}
		if ls.Error != "" {
			s.a.Log.Warn("lock overlay error", "err", ls.Error)
		}
		s.setState(func() { s.locked = ls.Locked })
	case helperipc.TSites:
		var sites helperipc.Sites
		if f.Decode(&sites) == nil && s.a.pm != nil {
			s.a.pm.setSites(sites.Hosts)
		}
	case helperipc.TLog:
		var l helperipc.LogLine
		if f.Decode(&l) == nil {
			s.a.Log.Info("helper: "+l.Msg, "level", l.Level)
		}
	default:
		s.mu.Lock()
		fn := s.onFrame
		s.mu.Unlock()
		if fn != nil {
			fn(f)
		}
	}
}

func (s *supervisor) setState(change func()) {
	s.mu.Lock()
	change()
	s.mu.Unlock()
	s.a.stateChanged()
}

// stop asks the helper to exit by closing its stdin, then kills it.
func (s *supervisor) stop(hc *helperConn) {
	s.mu.Lock()
	if s.cur == hc {
		s.cur = nil
	}
	s.mu.Unlock()
	hc.proc.Stdin().Close()
	select {
	case <-hc.done:
	case <-time.After(3 * time.Second):
		hc.proc.Kill()
	}
}

// SetScreen stores the desired capture (nil stops it) and applies it if a
// helper is running. Without one it reports why; the helper picks the
// request up when it starts.
func (s *supervisor) SetScreen(p *helperipc.ScreenRequest) (running bool, note string, err error) {
	s.mu.Lock()
	s.screen = p
	hc, caps, hasSess, sess := s.cur, s.caps, s.hasSess, s.session
	s.mu.Unlock()
	if hc == nil {
		if p == nil {
			return false, "", nil
		}
		return false, screenNote(hasSess, sess), nil
	}
	if p == nil {
		return true, "", hc.w.JSON(helperipc.TScreenStop, nil)
	}
	if !caps.Screen {
		// Helper still starting (no hello yet): the hello handler sends it.
		return false, "starting desktop helper", nil
	}
	return true, "", hc.w.JSON(helperipc.TScreenStart, *p)
}

func screenNote(hasSess bool, sess platform.Session) string {
	switch {
	case !hasSess:
		return "No user logged in; the screen shows after login"
	case sess.Kind == platform.SessionWayland:
		return "Wayland session: screen capture needs an X11 (Xorg) session"
	case !sess.HasDesktop():
		return "No graphical desktop in the active session"
	}
	return "Starting desktop helper…"
}

// SetLock stores the desired state and applies it if a helper is running.
func (s *supervisor) SetLock(locked bool, message string) (applied bool, note string, err error) {
	if _, err := s.a.Store.Update(func(st *State) { st.Locked, st.LockMessage = locked, message }); err != nil {
		return false, "", err
	}
	s.mu.Lock()
	hc, caps, hasSess, sess := s.cur, s.caps, s.hasSess, s.session
	s.mu.Unlock()
	if hc == nil || !caps.Lock {
		return false, lockNote(hasSess, sess), nil
	}
	return true, "", hc.w.JSON(helperipc.TLock, helperipc.LockRequest{Locked: locked, Message: message})
}

// Send forwards a message to the running helper (screen and input, MVP 3).
func (s *supervisor) Send(t string, v any) error {
	s.mu.Lock()
	hc := s.cur
	s.mu.Unlock()
	if hc == nil {
		return errors.New("no session helper running")
	}
	return hc.w.JSON(t, v)
}

func lockNote(hasSess bool, sess platform.Session) string {
	switch {
	case !hasSess:
		return "no user logged in; applies at login"
	case sess.Kind == platform.SessionWayland:
		return "Wayland session: lock is not supported, use an X11 (Xorg) session"
	case !sess.HasDesktop():
		return "no graphical desktop in the active session"
	}
	return "starting desktop helper"
}

// Status is the helper's view for telemetry.
type helperStatus struct {
	Caps   helperipc.Caps
	User   string
	Locked bool
	Note   string
}

func (s *supervisor) Status() helperStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := helperStatus{Caps: s.caps, User: s.user, Locked: s.locked}
	if s.cur == nil || !s.caps.Lock {
		st.Note = lockNote(s.hasSess, s.session)
	}
	return st
}
