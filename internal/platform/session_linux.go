//go:build linux

package platform

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Lock, screen and input work in X11 sessions; Wayland sessions are
// detected at runtime and reported through the lock note.
func lockSupported() bool   { return true }
func remoteSupported() bool { return true }

// ActiveSession finds the active local graphical session via loginctl.
func ActiveSession() (Session, bool, error) {
	out, err := exec.Command("loginctl", "list-sessions", "--no-legend").Output()
	if err != nil {
		return Session{}, false, fmt.Errorf("loginctl: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 {
			continue
		}
		p, err := sessionProps(fields[0])
		if err != nil {
			continue
		}
		if p["Active"] != "yes" || p["Remote"] == "yes" || p["Class"] != "user" {
			continue
		}
		if p["Type"] != SessionX11 && p["Type"] != SessionWayland {
			continue
		}
		uid, err := strconv.ParseUint(p["User"], 10, 32)
		if err != nil {
			continue
		}
		s := Session{ID: fields[0], User: p["Name"], Kind: p["Type"], UID: uint32(uid)}
		if u, err := user.LookupId(p["User"]); err == nil {
			if gid, err := strconv.ParseUint(u.Gid, 10, 32); err == nil {
				s.GID = uint32(gid)
			}
			s.Home = u.HomeDir
		}
		if s.Kind == SessionX11 {
			s.Display, s.XAuthority = findX11Env(s.UID, s.Home)
			if p["Display"] != "" {
				s.Display = p["Display"]
			}
		}
		return s, true, nil
	}
	return Session{}, false, nil
}

func sessionProps(id string) (map[string]string, error) {
	out, err := exec.Command("loginctl", "show-session", id,
		"-p", "Active", "-p", "Remote", "-p", "Type", "-p", "Class", "-p", "Name", "-p", "User", "-p", "Display").Output()
	if err != nil {
		return nil, err
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			props[k] = v
		}
	}
	return props, nil
}

// findX11Env reads DISPLAY and XAUTHORITY from a process of the session
// user (display managers put the auth file in different places).
func findX11Env(uid uint32, home string) (display, xauth string) {
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range procs {
		fi, err := os.Stat(dir)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		env, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			continue
		}
		var d, x string
		for _, kv := range bytes.Split(env, []byte{0}) {
			if v, ok := bytes.CutPrefix(kv, []byte("DISPLAY=")); ok {
				d = string(v)
			} else if v, ok := bytes.CutPrefix(kv, []byte("XAUTHORITY=")); ok {
				x = string(v)
			}
		}
		if d != "" {
			display, xauth = d, x
			if xauth != "" {
				break
			}
		}
	}
	if xauth == "" {
		for _, c := range []string{fmt.Sprintf("/run/user/%d/gdm/Xauthority", uid), filepath.Join(home, ".Xauthority")} {
			if _, err := os.Stat(c); err == nil {
				xauth = c
				break
			}
		}
	}
	return display, xauth
}

// StartHelper runs the helper as the session user with access to its X display.
func StartHelper(exe string, args []string, s Session) (HelperProc, error) {
	if !s.HasDesktop() {
		return nil, fmt.Errorf("session %s (%s) has no usable desktop", s.ID, s.Kind)
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: s.UID, Gid: s.GID},
		Setsid:     true,
	}
	cmd.Dir = "/"
	cmd.Env = []string{
		"DISPLAY=" + s.Display,
		"XAUTHORITY=" + s.XAuthority,
		"HOME=" + s.Home,
		"USER=" + s.User,
		"LOGNAME=" + s.User,
		"PATH=/usr/local/bin:/usr/bin:/bin",
		fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d", s.UID),
	}
	cmd.Stderr = os.Stderr // ends up in the service journal
	return StartExec(cmd)
}

// NewDesktop connects to the X display named by $DISPLAY.
func NewDesktop() (Desktop, error) {
	if os.Getenv("DISPLAY") == "" {
		return NoDesktop(), nil
	}
	return newX11Desktop()
}
