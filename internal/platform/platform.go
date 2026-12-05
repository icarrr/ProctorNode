// Package platform isolates OS-specific behaviour (PRD §29). Core agent code
// asks this package what the machine can do instead of calling OS APIs.
//
// OS-specific code lives in files with _windows.go / _linux.go / _other.go
// suffixes in this package. Capabilities reports only what the running build
// can actually do, so the console never offers an unsupported action.
package platform

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/icarrr/proctornode/internal/protocol"
)

// ErrUnsupported is returned by operations this platform cannot perform.
var ErrUnsupported = errors.New("not supported on this platform")

// Capabilities reports what this agent build supports on this machine.
func Capabilities() protocol.Capabilities {
	return protocol.Capabilities{
		Monitoring:   true,
		Processes:    true,
		Power:        powerSupported(),
		FileTransfer: true,
		Lock:         lockSupported(),
		Screen:       remoteSupported(),
		Input:        remoteSupported(),
		KeepAwake:    keepAwakeSupported(),
		Notify:       lockSupported(), // the banner needs the same desktop session as the lock overlay
		// Replacing the binary needs the same privilege as power actions:
		// the Windows service (SYSTEM) or root on Linux. Never a dev Mac.
		SelfUpdate: powerSupported(),
	}
}

// Power restarts or shuts down the machine.
type Power interface {
	Restart() error
	Shutdown() error
}

// SystemPower is the real implementation for this OS.
func SystemPower() Power { return systemPower{} }

type systemPower struct{}

// DefaultAgentDataDir is where the agent keeps its identity and files when
// running as a system service.
func DefaultAgentDataDir() string {
	switch runtime.GOOS {
	case "windows":
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "ProctorNode")
		}
		return `C:\ProgramData\ProctorNode`
	case "darwin":
		return "/Library/Application Support/ProctorNode"
	default:
		return "/var/lib/proctornode"
	}
}

// DefaultFilesDir is where received files go unless the operator picks a
// destination. It must be readable by the student account.
func DefaultFilesDir(agentDataDir string) string {
	switch runtime.GOOS {
	case "windows":
		pub := os.Getenv("PUBLIC")
		if pub == "" {
			pub = `C:\Users\Public`
		}
		return filepath.Join(pub, "Documents", "ProctorNode")
	case "linux":
		return "/var/lib/proctornode/files"
	default:
		return filepath.Join(agentDataDir, "files")
	}
}

// SystemDiskPath is the volume whose usage is reported as "Disk".
func SystemDiskPath() string {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("SystemDrive"); d != "" {
			return d + `\`
		}
		return `C:\`
	}
	return "/"
}
