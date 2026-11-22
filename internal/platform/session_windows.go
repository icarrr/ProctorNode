//go:build windows

package platform

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

func lockSupported() bool   { return true }
func remoteSupported() bool { return true }

const noSession = 0xFFFFFFFF

// ActiveSession returns the session attached to the physical console, if a
// user is logged in to it.
func ActiveSession() (Session, bool, error) {
	id := windows.WTSGetActiveConsoleSessionId()
	if id == noSession {
		return Session{}, false, nil
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(id, &tok); err != nil {
		// ERROR_NO_TOKEN: nobody logged in (login screen).
		return Session{}, false, nil
	}
	defer tok.Close()
	name := ""
	if tu, err := tok.GetTokenUser(); err == nil {
		if account, _, _, err := tu.User.Sid.LookupAccount(""); err == nil {
			name = account
		}
	}
	return Session{ID: strconv.FormatUint(uint64(id), 10), User: name, Kind: SessionWindows}, true, nil
}

// StartHelper starts exe in the user's session on the interactive desktop
// (winsta0\default) with stdin/stdout pipes, like a console child.
func StartHelper(exe string, args []string, s Session) (HelperProc, error) {
	id, err := strconv.ParseUint(s.ID, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("bad session id %q", s.ID)
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(uint32(id), &tok); err != nil {
		return nil, fmt.Errorf("WTSQueryUserToken: %w", err)
	}
	defer tok.Close()

	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		return nil, fmt.Errorf("CreateEnvironmentBlock: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)

	sa := &windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(*sa))

	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, sa, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, sa, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	// Parent ends must not leak into the child.
	windows.SetHandleInformation(inW, windows.HANDLE_FLAG_INHERIT, 0)
	windows.SetHandleInformation(outR, windows.HANDLE_FLAG_INHERIT, 0)

	nulName, _ := windows.UTF16PtrFromString("NUL")
	nul, err := windows.CreateFile(nulName, windows.GENERIC_WRITE, windows.FILE_SHARE_WRITE, sa,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		nul = outW // unlikely; stderr then shares stdout, helper never writes to it
	}

	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := windows.StartupInfo{
		Desktop:    desktop,
		Flags:      windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW,
		ShowWindow: windows.SW_HIDE,
		StdInput:   inR,
		StdOutput:  outW,
		StdErr:     nul,
	}
	si.Cb = uint32(unsafe.Sizeof(si))

	exe16, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return nil, err
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(tok, exe16, cmdline, nil, nil, true,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW, env, nil, &si, &pi)

	// Child ends belong to the child now (or are useless on failure).
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if nul != outW {
		windows.CloseHandle(nul)
	}
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	return &winProc{
		h:   pi.Process,
		pid: int(pi.ProcessId),
		in:  os.NewFile(uintptr(inW), "helper-stdin"),
		out: os.NewFile(uintptr(outR), "helper-stdout"),
	}, nil
}

type winProc struct {
	h   windows.Handle
	pid int
	in  *os.File
	out *os.File
}

func (p *winProc) Stdin() io.WriteCloser { return p.in }
func (p *winProc) Stdout() io.ReadCloser { return p.out }
func (p *winProc) Pid() int              { return p.pid }
func (p *winProc) Kill() error           { return windows.TerminateProcess(p.h, 1) }

func (p *winProc) Wait() error {
	defer windows.CloseHandle(p.h)
	if _, err := windows.WaitForSingleObject(p.h, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.h, &code); err != nil {
		return err
	}
	if code != 0 {
		return errors.New("helper exited with code " + strconv.FormatUint(uint64(code), 10))
	}
	return nil
}

// NewDesktop starts the UI thread for the lock overlay.
func NewDesktop() (Desktop, error) { return newWinDesktop() }
