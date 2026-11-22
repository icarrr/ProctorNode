//go:build !windows && !linux

package platform

// macOS (dev only) has no session helper: lock, screen and input are unsupported.

func lockSupported() bool   { return false }
func remoteSupported() bool { return false }

// ActiveSession reports no usable session.
func ActiveSession() (Session, bool, error) { return Session{}, false, nil }

// StartHelper is unsupported here.
func StartHelper(exe string, args []string, s Session) (HelperProc, error) {
	return nil, ErrUnsupported
}

// NewDesktop returns a desktop with no capabilities.
func NewDesktop() (Desktop, error) { return NoDesktop(), nil }
