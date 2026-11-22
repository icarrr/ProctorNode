//go:build windows

package platform

import (
	"fmt"
	"os/exec"
)

// The agent service runs as LocalSystem, which holds SeShutdownPrivilege.
func powerSupported() bool { return true }

// /f closes applications without asking: the operator confirmed the action,
// and a dialog no one answers would leave the PC half shut down.
func (systemPower) Restart() error {
	return runShutdown("/r", "/f", "/t", "0", "/c", "ProctorNode: restart requested by operator")
}

func (systemPower) Shutdown() error {
	return runShutdown("/s", "/f", "/t", "0", "/c", "ProctorNode: shutdown requested by operator")
}

func runShutdown(args ...string) error {
	out, err := exec.Command("shutdown.exe", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("shutdown.exe: %v: %s", err, out)
	}
	return nil
}
