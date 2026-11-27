//go:build windows

package platform

import (
	"fmt"
	"runtime"
	"sync"
)

var procSetThreadExecutionState = kern32.NewProc("SetThreadExecutionState")

const (
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
	esContinuous      = 0x80000000
)

func keepAwakeSupported() bool { return true }

// holdExecutionState keeps flags in force until the returned channel is
// closed. SetThreadExecutionState is per thread, so the request lives on a
// goroutine locked to its OS thread; the thread exits with it.
func holdExecutionState(flags uintptr) (chan struct{}, error) {
	stop := make(chan struct{})
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
		r, _, err := procSetThreadExecutionState.Call(esContinuous | flags)
		if r == 0 {
			started <- fmt.Errorf("SetThreadExecutionState: %v", err)
			return
		}
		started <- nil
		<-stop
		procSetThreadExecutionState.Call(esContinuous)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return stop, nil
}

type winAwake struct {
	mu   sync.Mutex
	stop chan struct{}
}

var systemAwake KeepAwake = &winAwake{}

// Set from the service: no system sleep, no display power-off.
func (w *winAwake) Set(on bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if on == (w.stop != nil) {
		return nil
	}
	if !on {
		close(w.stop)
		w.stop = nil
		return nil
	}
	stop, err := holdExecutionState(esSystemRequired | esDisplayRequired)
	if err != nil {
		return err
	}
	w.stop = stop
	return nil
}

func (w *winAwake) Held() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stop != nil
}

// SetAwake holds the display in the user's session too (some display
// timeouts only honour requests from the interactive session).
func (d *winDesktop) SetAwake(on bool) error {
	d.awakeMu.Lock()
	defer d.awakeMu.Unlock()
	if on == (d.awakeStop != nil) {
		return nil
	}
	if !on {
		close(d.awakeStop)
		d.awakeStop = nil
		return nil
	}
	stop, err := holdExecutionState(esDisplayRequired)
	if err != nil {
		return err
	}
	d.awakeStop = stop
	return nil
}
