//go:build windows

package platform

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetWindowTextW = user32.NewProc("GetWindowTextW")

// One callback for the whole process: Windows callbacks are never freed.
var (
	browserMu   sync.Mutex
	browserWins []windows.HWND
	browserCB   = sync.OnceValue(func() uintptr {
		return syscall.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
			var buf [64]uint16
			// The window class of every Chromium browser, Chrome and Edge included.
			if n, err := windows.GetClassName(hwnd, &buf[0], int32(len(buf))); err == nil &&
				windows.UTF16ToString(buf[:n]) == "Chrome_WidgetWin_1" && windows.IsWindowVisible(hwnd) {
				browserWins = append(browserWins, hwnd)
			}
			return 1 // keep enumerating
		})
	})
)

func browserWindows() []windows.HWND {
	browserMu.Lock()
	defer browserMu.Unlock()
	browserWins = nil
	windows.EnumWindows(browserCB(), nil)
	return browserWins
}

func (d *winDesktop) BrowserTitles() []string {
	var titles []string
	for _, w := range browserWindows() {
		var buf [512]uint16
		if n, _, _ := procGetWindowTextW.Call(uintptr(w), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n > 0 {
			titles = append(titles, windows.UTF16ToString(buf[:n]))
		}
	}
	return titles
}

// RefreshBrowserPolicies starts each open Chrome or Edge once more with a
// switch that only makes the running one reload its policies (Chrome 142+).
// --no-startup-window keeps older versions from opening a window instead.
func (d *winDesktop) RefreshBrowserPolicies() error {
	done := map[string]bool{}
	var errs []error
	for _, w := range browserWindows() {
		exe, err := windowExe(w)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		name := strings.ToLower(filepath.Base(exe))
		if done[exe] || name != "chrome.exe" && name != "msedge.exe" {
			continue
		}
		done[exe] = true
		cmd := exec.Command(exe, "--refresh-platform-policy", "--no-startup-window")
		if err := cmd.Start(); err != nil {
			errs = append(errs, err)
			continue
		}
		go cmd.Wait()
	}
	return errors.Join(errs...)
}

// windowExe returns the program that owns a window.
func windowExe(w windows.HWND) (string, error) {
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(w, &pid); err != nil {
		return "", err
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}
