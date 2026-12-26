package agent

import (
	"context"
	"encoding/binary"
	"image"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

// TestHelperProcess is not a real test: the supervisor tests re-execute the
// test binary with PN_FAKE_HELPER=1 to get a real child process that speaks
// the helper protocol, backed by a desktop that records calls to a file.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("PN_FAKE_HELPER") != "1" {
		t.Skip("helper process for supervisor tests")
	}
	d := &recordingDesktop{path: os.Getenv("PN_FAKE_STATE")}
	RunSessionHelper(os.Stdin, os.Stdout, d, "student")
	os.Exit(0)
}

type recordingDesktop struct{ path string }

func (d *recordingDesktop) Caps() helperipc.Caps {
	return helperipc.Caps{Lock: true, Screen: true, Input: true}
}
func (d *recordingDesktop) Lock(m string) error {
	return os.WriteFile(d.path, []byte("locked:"+m), 0o644)
}
func (d *recordingDesktop) Unlock() error { return os.WriteFile(d.path, []byte("unlocked"), 0o644) }
func (d *recordingDesktop) Close() error  { return nil }
func (d *recordingDesktop) Capture() (*image.RGBA, error) {
	if os.Getenv("PN_FAKE_NOISE") == "1" { // every tile changes and compresses badly, like a playing video
		img := image.NewRGBA(image.Rect(0, 0, 640, 384))
		for i := 0; i+8 <= len(img.Pix); i += 8 {
			binary.LittleEndian.PutUint64(img.Pix[i:], rand.Uint64())
		}
		return img, nil
	}
	return image.NewRGBA(image.Rect(0, 0, 320, 200)), nil
}

// Inject and Banner append to side files so the parent test can check them.
func (d *recordingDesktop) Inject(ev protocol.InputEvent) error {
	return appendLine(d.path+".input", ev.Kind+":"+ev.Code)
}
func (d *recordingDesktop) Banner(text string) error { return appendLine(d.path+".banner", text) }
func (d *recordingDesktop) SetAwake(on bool) error {
	return os.WriteFile(d.path+".awake", []byte(strconv.FormatBool(on)), 0o644)
}

// RefreshBrowserPolicies records the website rules in force when it is called.
func (d *recordingDesktop) RefreshBrowserPolicies() error {
	b, _ := os.ReadFile(d.path + ".web")
	return appendLine(d.path+".refresh", string(b))
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line + "\n")
	return err
}

type supervisorHarness struct {
	a       *Agent
	sup     *supervisor
	state   string
	starts  atomic.Int32
	lastPID atomic.Int64
	user    atomic.Value
}

func newSupervisorHarness(t *testing.T, initial State) *supervisorHarness {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.Save(initial)
	h := &supervisorHarness{state: filepath.Join(t.TempDir(), "overlay")}
	h.user.Store("student")
	h.a = &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h.sup = newSupervisor(h.a)
	h.a.sup = h.sup
	h.sup.poll = 100 * time.Millisecond
	h.sup.findSession = func() (platform.Session, bool, error) {
		return platform.Session{Kind: platform.SessionWindows, ID: "1", User: h.user.Load().(string)}, true, nil
	}
	h.sup.start = func(platform.Session) (platform.HelperProc, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
		cmd.Env = append(os.Environ(), "PN_FAKE_HELPER=1", "PN_FAKE_STATE="+h.state)
		p, err := platform.StartExec(cmd)
		if err == nil {
			h.starts.Add(1)
			h.lastPID.Store(int64(p.Pid()))
		}
		return p, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.sup.run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return h
}

func (h *supervisorHarness) overlay() string {
	b, _ := os.ReadFile(h.state)
	return string(b)
}

func TestSupervisorReappliesLockAfterRestart(t *testing.T) {
	h := newSupervisorHarness(t, State{Locked: true, LockMessage: "Exam in progress"})

	// Desired state from agent.json is applied as soon as the helper starts.
	waitFor(t, "initial lock", func() bool {
		return h.overlay() == "locked:Exam in progress" && h.sup.Status().Locked
	})
	if st := h.sup.Status(); st.User != "student" || !st.Caps.Lock {
		t.Fatalf("status: %+v", st)
	}

	// Student kills the helper: it comes back and locks again.
	firstPID := h.lastPID.Load()
	os.Remove(h.state)
	proc, _ := os.FindProcess(int(firstPID))
	proc.Kill()
	waitFor(t, "respawn with lock", func() bool {
		return h.lastPID.Load() != firstPID && h.overlay() == "locked:Exam in progress"
	})

	// Unlock from the console.
	applied, note, err := h.sup.SetLock(false, "")
	if err != nil || !applied || note != "" {
		t.Fatalf("SetLock: %v %v %q", applied, err, note)
	}
	waitFor(t, "unlock", func() bool { return h.overlay() == "unlocked" && !h.sup.Status().Locked })
	if st, _ := h.a.Store.Load(); st.Locked {
		t.Fatal("desired state not persisted")
	}
}

func TestSupervisorRestartsOnUserChange(t *testing.T) {
	h := newSupervisorHarness(t, State{})
	waitFor(t, "helper up", func() bool { return h.sup.Status().Caps.Lock })
	before := h.starts.Load()

	h.user.Store("other-student")
	waitFor(t, "restart for new user", func() bool { return h.starts.Load() > before && h.sup.Status().Caps.Lock })
}

func TestSupervisorWithoutSessionQueuesLock(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	sup := newSupervisor(a)
	a.sup = sup
	sup.findSession = func() (platform.Session, bool, error) { return platform.Session{}, false, nil }
	sup.reconcile()

	applied, note, err := sup.SetLock(true, "")
	if err != nil || applied || !strings.Contains(note, "no user logged in") {
		t.Fatalf("SetLock without session: %v %q %v", applied, note, err)
	}
	if st, _ := store.Load(); !st.Locked {
		t.Fatal("desired lock not stored for later")
	}
	tel := a.telemetry()
	if tel.Locked || !strings.Contains(tel.LockNote, "no user logged in") {
		t.Fatalf("telemetry: %+v", tel)
	}
}

func TestLockNoteForWayland(t *testing.T) {
	note := lockNote(true, platform.Session{Kind: platform.SessionWayland})
	if !strings.Contains(note, "Wayland") {
		t.Fatalf("note: %q", note)
	}
}

func TestSupervisorResumesScreenAfterHelperRestart(t *testing.T) {
	h := newSupervisorHarness(t, State{})
	var tiles atomic.Int32
	h.sup.mu.Lock()
	h.sup.onFrame = func(f helperipc.Frame) {
		if f.Kind == helperipc.KindBinary {
			tiles.Add(1)
		}
	}
	h.sup.mu.Unlock()

	// Requested whether or not the helper is up yet: it streams once it is.
	if _, _, err := h.sup.SetScreen(&helperipc.ScreenRequest{Width: 320, FPS: 10, Quality: 50}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first tiles", func() bool { return tiles.Load() > 0 })

	// Helper dies (student logs out, crash): the new helper streams again by itself.
	firstPID := h.lastPID.Load()
	proc, _ := os.FindProcess(int(firstPID))
	proc.Kill()
	waitFor(t, "respawn", func() bool { return h.lastPID.Load() != firstPID })
	tiles.Store(0) // the new helper's keyframe has not arrived yet: it needs hello first
	waitFor(t, "tiles after restart", func() bool { return tiles.Load() > 0 })

	// Stopped: a later restart does not resume capture.
	if _, _, err := h.sup.SetScreen(nil); err != nil {
		t.Fatal(err)
	}
	secondPID := h.lastPID.Load()
	proc, _ = os.FindProcess(int(secondPID))
	proc.Kill()
	waitFor(t, "respawn", func() bool { return h.lastPID.Load() != secondPID && h.sup.Status().Caps.Screen })
	time.Sleep(300 * time.Millisecond)
	tiles.Store(0)
	time.Sleep(300 * time.Millisecond)
	if n := tiles.Load(); n != 0 {
		t.Fatalf("stopped stream resumed after restart: %d tiles", n)
	}
}

func TestSupervisorWithoutSessionQueuesScreen(t *testing.T) {
	store, _ := NewStore(t.TempDir())
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	sup := newSupervisor(a)
	sup.findSession = func() (platform.Session, bool, error) { return platform.Session{}, false, nil }
	sup.reconcile()
	running, note, err := sup.SetScreen(&helperipc.ScreenRequest{Width: 640, FPS: 5})
	if err != nil || running || !strings.Contains(note, "No user logged in") {
		t.Fatalf("SetScreen without session: %v %q %v", running, note, err)
	}
	if sup.screen == nil {
		t.Fatal("desired capture not kept for the next helper")
	}
}

func TestSupervisorReappliesKeepAwakeAfterRestart(t *testing.T) {
	h := newSupervisorHarness(t, State{KeepAwake: true})
	awake := func() string { b, _ := os.ReadFile(h.state + ".awake"); return string(b) }
	waitFor(t, "helper keeps the session awake", func() bool { return awake() == "true" })

	firstPID := h.lastPID.Load()
	os.Remove(h.state + ".awake")
	proc, _ := os.FindProcess(int(firstPID))
	proc.Kill()
	waitFor(t, "respawned helper keeps it awake", func() bool { return h.lastPID.Load() != firstPID && awake() == "true" })
}
