//go:build linux

package platform

import (
	"fmt"
	"os"
	"os/exec"
)

// Rebooting needs root; an agent run as a normal user (development) reports
// no power capability instead of failing every request.
func powerSupported() bool { return os.Geteuid() == 0 }

func (systemPower) Restart() error  { return systemctl("reboot", "-r") }
func (systemPower) Shutdown() error { return systemctl("poweroff", "-h") }

// systemctl runs `systemctl <verb>`, falling back to `shutdown <flag> now`
// on systems without systemd.
func systemctl(verb, shutdownFlag string) error {
	if path, err := exec.LookPath("systemctl"); err == nil {
		if out, err := exec.Command(path, verb).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", verb, err, out)
		}
		return nil
	}
	if out, err := exec.Command("shutdown", shutdownFlag, "now").CombinedOutput(); err != nil {
		return fmt.Errorf("shutdown %s: %v: %s", shutdownFlag, err, out)
	}
	return nil
}
