//go:build linux

package platform

import (
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/jezek/xgb/dpms"
	"github.com/jezek/xgb/xproto"
)

func keepAwakeSupported() bool {
	_, err := exec.LookPath("systemd-inhibit")
	return err == nil
}

// linuxAwake holds a logind sleep+idle inhibitor through systemd-inhibit.
// The inhibited command is `cat` reading a pipe from the agent: closing the
// pipe releases the lock, and if the agent dies the pipe closes too, so a
// crash never leaves a machine that can't sleep.
type linuxAwake struct {
	mu    sync.Mutex
	stdin io.WriteCloser
	done  chan struct{}
}

var systemAwake KeepAwake = &linuxAwake{}

func (l *linuxAwake) Set(on bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	running := l.done != nil && !closed(l.done)
	if on == running {
		return nil
	}
	if !on {
		l.stdin.Close()
		l.stdin, l.done = nil, nil
		return nil
	}
	path, err := exec.LookPath("systemd-inhibit")
	if err != nil {
		return errors.New("systemd-inhibit not found (needs systemd-logind)")
	}
	cmd := exec.Command(path, "--what=sleep:idle", "--who=ProctorNode", "--why=Operator keep-awake", "--mode=block", "cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	l.stdin, l.done = stdin, done
	return nil
}

func (l *linuxAwake) Held() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done != nil && !closed(l.done)
}

func closed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// SetAwake stops the X screensaver and DPMS display power-off in the
// student's session; DPMS is re-enabled when switched off if it was on.
func (d *x11Desktop) SetAwake(on bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if on == (d.awakeStop != nil) {
		return nil
	}
	dpmsOK := dpms.Init(d.conn) == nil
	if !on {
		close(d.awakeStop)
		d.awakeStop = nil
		if dpmsOK && d.dpmsWasOn {
			dpms.Enable(d.conn)
		}
		return nil
	}
	if dpmsOK {
		if info, err := dpms.Info(d.conn).Reply(); err == nil {
			d.dpmsWasOn = info.State
		}
		dpms.Disable(d.conn)
	}
	stop := make(chan struct{})
	d.awakeStop = stop
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			xproto.ForceScreenSaver(d.conn, xproto.ScreenSaverReset)
			select {
			case <-stop:
				return
			case <-t.C:
			}
		}
	}()
	return nil
}
