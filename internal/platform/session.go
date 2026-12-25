package platform

import (
	"image"
	"io"
	"os/exec"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/protocol"
)

// Session kinds.
const (
	SessionWindows = "windows"
	SessionX11     = "x11"
	SessionWayland = "wayland"
)

// Session is the interactive user session on the console of this machine.
// The agent service has no desktop of its own (Windows Session 0, systemd),
// so desktop work runs in a helper started inside this session.
type Session struct {
	ID         string
	User       string
	Kind       string
	Display    string // X11
	XAuthority string // X11
	UID, GID   uint32 // Linux
	Home       string // Linux
}

// Key identifies the session for change detection.
func (s Session) Key() string { return s.Kind + "/" + s.ID + "/" + s.User + "/" + s.Display }

// HasDesktop reports whether a helper can draw and capture in this session.
func (s Session) HasDesktop() bool {
	switch s.Kind {
	case SessionWindows:
		return true
	case SessionX11:
		return s.Display != ""
	}
	return false
}

// HelperProc is a running session helper.
type HelperProc interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Wait() error
	Kill() error
	Pid() int
}

// Desktop is the in-session UI the helper drives.
type Desktop interface {
	Caps() helperipc.Caps
	Lock(message string) error
	Unlock() error
	// Capture grabs the whole (virtual) screen.
	Capture() (*image.RGBA, error)
	// Inject replays a remote-control event; coordinates are relative to
	// the area Capture returns.
	Inject(ev protocol.InputEvent) error
	// Banner shows text in an always-on-top strip; "" hides it.
	Banner(text string) error
	Close() error
}

// TitleReader is implemented by desktops that can list the titles of open
// browser windows, used to notice blocked websites during an exam.
type TitleReader interface {
	BrowserTitles() []string
}

// PolicyRefresher is implemented by desktops that can make the user's open
// browsers reload their admin policies (see WebPolicy) without closing.
type PolicyRefresher interface {
	RefreshBrowserPolicies() error
}

// CursorReader is implemented by desktops that can report the pointer
// position (0..1, like InputEvent), used by self-tests to verify injection.
type CursorReader interface {
	CursorPos() (x, y float64, err error)
}

// execProc adapts exec.Cmd to HelperProc (Linux, tests).
type execProc struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

// StartExec starts cmd with piped stdin/stdout.
func StartExec(cmd *exec.Cmd) (HelperProc, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProc{cmd: cmd, in: in, out: out}, nil
}

func (p *execProc) Stdin() io.WriteCloser { return p.in }
func (p *execProc) Stdout() io.ReadCloser { return p.out }
func (p *execProc) Wait() error           { return p.cmd.Wait() }
func (p *execProc) Kill() error           { return p.cmd.Process.Kill() }
func (p *execProc) Pid() int              { return p.cmd.Process.Pid }

// noDesktop is used where no desktop is available; it can do nothing.
type noDesktop struct{}

func (noDesktop) Caps() helperipc.Caps             { return helperipc.Caps{} }
func (noDesktop) Lock(string) error                { return ErrUnsupported }
func (noDesktop) Unlock() error                    { return nil }
func (noDesktop) Close() error                     { return nil }
func (noDesktop) Capture() (*image.RGBA, error)    { return nil, ErrUnsupported }
func (noDesktop) Inject(protocol.InputEvent) error { return ErrUnsupported }
func (noDesktop) Banner(string) error              { return nil }

// NoDesktop returns a Desktop with no capabilities.
func NoDesktop() Desktop { return noDesktop{} }
