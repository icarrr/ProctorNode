//go:build !windows && !linux

package platform

// macOS is not an agent target (see docs/MEMORY.md); a dev agent on a Mac
// reports no power capability so nobody reboots their laptop by accident.
func powerSupported() bool { return false }

func (systemPower) Restart() error  { return ErrUnsupported }
func (systemPower) Shutdown() error { return ErrUnsupported }
