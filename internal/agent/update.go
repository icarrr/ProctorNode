package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/protocol"
)

// Self-update (agent.update): the console names one of its own agent builds
// (/install/agent/<os>-<arch>) and its SHA-256. The agent downloads it next to
// its executable, checks the hash, runs "<new> version" as a smoke test, swaps
// the files and exits. The service manager restarts it on the new binary
// (systemd Restart=always, Windows recovery action), and the desired state
// (lock, keep-awake, screen, policy) is re-applied as after any restart.

const (
	updatePathPrefix = "/install/agent/"
	maxUpdateSize    = 256 << 20
	smokeTestTimeout = 15 * time.Second
	updateExitCode   = 3 // non-zero, so the Windows recovery action restarts the service
)

func (a *Agent) executable() (string, error) {
	if a.Executable != "" {
		return a.Executable, nil
	}
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p, nil
}

func (a *Agent) exit(code int) {
	if a.Exit != nil {
		a.Exit(code)
		return
	}
	os.Exit(code)
}

// smokeTest runs the downloaded binary's "version" command: a wrong-arch or
// broken build fails here instead of taking the agent down.
func (a *Agent) smokeTest(ctx context.Context, path string) error {
	if a.SmokeTest != nil {
		return a.SmokeTest(ctx, path)
	}
	ctx, cancel := context.WithTimeout(ctx, smokeTestTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("new binary does not run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// binarySHA256 hashes the running executable once; "" if it can't be read.
func (a *Agent) binarySHA256() string {
	a.sumOnce.Do(func() {
		exe, err := a.executable()
		if err == nil {
			a.binarySum, err = fileSHA256(exe)
		}
		if err != nil {
			a.Log.Warn("cannot hash own executable; console will not know if it is outdated", "err", err)
		}
	})
	return a.binarySum
}

// cleanupUpdate removes what an earlier update left behind: the Windows
// "<exe>.old" (the old binary can't be deleted while it runs) and a "<exe>.new"
// from an update interrupted before the swap.
func (a *Agent) cleanupUpdate() {
	exe, err := a.executable()
	if err != nil {
		return
	}
	for _, p := range []string{exe + ".old", exe + ".new"} {
		if err := os.Remove(p); err == nil {
			a.Log.Info("removed leftover from an agent update", "path", p)
		}
	}
}

// startUpdate validates an agent.update request and runs it in the
// background, because the download may outlast the command timeout.
func (a *Agent) startUpdate(p protocol.AgentUpdateParams) protocol.Result {
	sum := strings.ToLower(p.SHA256)
	if !strings.HasPrefix(p.Path, updatePathPrefix) || strings.Contains(p.Path, "..") || len(sum) != 64 {
		return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid agent.update params"))
	}
	if _, err := hex.DecodeString(sum); err != nil {
		return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid agent.update params"))
	}
	if cur := a.binarySHA256(); cur != "" && cur == sum {
		return protocol.ResultOK(map[string]bool{"up_to_date": true})
	}
	if !a.updating.CompareAndSwap(false, true) {
		return protocol.ResultError(protocol.CodeError, errors.New("an update is already in progress"))
	}
	a.Log.Warn("agent update requested by console", "from", p.Path, "sha256", sum)
	go func() {
		if err := a.runUpdate(context.Background(), p.Path, sum); err != nil {
			a.updating.Store(false)
			a.Log.Error("agent update failed; still running the old version", "err", err)
			a.emit(protocol.EventUpdateFailed, protocol.AgentUpdateFailed{Error: err.Error()})
			return
		}
		a.Log.Warn("agent updated; exiting so the service manager restarts the new version")
		a.exit(updateExitCode)
	}()
	return protocol.ResultOK(nil)
}

// runUpdate downloads, verifies, tests and swaps in the new binary. On error
// the running binary is untouched.
func (a *Agent) runUpdate(ctx context.Context, path, sum string) error {
	exe, err := a.executable()
	if err != nil {
		return fmt.Errorf("locate own executable: %w", err)
	}
	st, err := a.Store.Load()
	if err != nil {
		return err
	}
	client := a.currentClient()
	if client == nil {
		return errors.New("not connected to the console")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(st.ServerURL, "/")+path, nil)
	if err != nil {
		return err
	}
	dl := *client
	dl.Timeout = 0 // bounded by ctx instead
	resp, err := dl.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: console returned %s", resp.Status)
	}

	next := exe + ".new"
	out, err := os.OpenFile(next, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("write new binary: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			os.Remove(next)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, maxUpdateSize+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	if n > maxUpdateSize {
		return errors.New("download: binary too large")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("checksum mismatch: got %s", got)
	}
	os.Chmod(next, 0o755) // umask may have masked the mode
	if err := a.smokeTest(ctx, next); err != nil {
		return err
	}
	if err := swapBinary(exe, next); err != nil {
		return err
	}
	ok = true
	return nil
}

// swapBinary puts next in place of exe. Linux replaces the file atomically
// (the running process keeps the old inode). Windows can't overwrite a
// running .exe but can rename it, so the old one moves to "<exe>.old" first
// and is deleted on the next start.
func swapBinary(exe, next string) error {
	if runtime.GOOS != "windows" {
		if err := os.Rename(next, exe); err != nil {
			return fmt.Errorf("replace binary: %w", err)
		}
		return nil
	}
	old := exe + ".old"
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return fmt.Errorf("move old binary aside: %w", err)
	}
	if err := os.Rename(next, exe); err != nil {
		os.Rename(old, exe) // put it back so the service still starts
		return fmt.Errorf("replace binary: %w", err)
	}
	return nil
}
