// Command proctornode-agent runs on client computers as an OS service
// (Windows SCM, systemd). It enrolls with the console and reports telemetry.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/kardianos/service"
	"golang.org/x/term"

	"github.com/icarrr/proctornode/internal/agent"
	"github.com/icarrr/proctornode/internal/discovery"
	"github.com/icarrr/proctornode/internal/logging"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

var version = "dev" // set with -ldflags "-X main.version=…"

const usage = `ProctorNode Agent %s

Usage:
  proctornode-agent [run] [flags]      run in the foreground (default)
  proctornode-agent install [flags]    save settings and install as a system service
  proctornode-agent uninstall          remove the system service
  proctornode-agent start|stop|status  control the installed service
                                       (stop and uninstall ask for the console's stop code)
  proctornode-agent selftest [--input] check lock, screen capture and input on this desktop
  proctornode-agent version

Flags:
  --server URL          console URL, e.g. https://192.168.10.10:8443 (omit to use LAN discovery)
  --fingerprint FP      console certificate fingerprint (recommended; otherwise trusted on first use),
                        or "public-ca" when --server is the console's public_url
  --data-dir DIR        state directory (default %s)
  --files-dir DIR       where received files are saved (default: Public Documents\ProctorNode on
                        Windows, /var/lib/proctornode/files on Linux)
  --discovery-port N    UDP port for console discovery (default %d, 0 disables)
  -v                    debug logging
`

type options struct {
	server, token, fingerprint, dataDir, filesDir string
	discoveryPort                                 int
	verbose                                       bool
}

func parseFlags(name string, args []string) options {
	var o options
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, version, platform.DefaultAgentDataDir(), discovery.DefaultPort) }
	fs.StringVar(&o.server, "server", "", "")
	// Deprecated: enrollment is open (an operator approves new devices).
	// Still accepted so older setup scripts keep working; the value is ignored.
	fs.StringVar(&o.token, "enroll-token", "", "")
	fs.StringVar(&o.fingerprint, "fingerprint", "", "")
	fs.StringVar(&o.dataDir, "data-dir", platform.DefaultAgentDataDir(), "")
	fs.StringVar(&o.filesDir, "files-dir", "", "")
	fs.IntVar(&o.discoveryPort, "discovery-port", discovery.DefaultPort, "")
	fs.BoolVar(&o.verbose, "v", false, "")
	fs.Parse(args)
	if abs, err := filepath.Abs(o.dataDir); err == nil {
		o.dataDir = abs
	}
	return o
}

// program adapts the agent to kardianos/service.
type program struct {
	opt    options
	log    *slog.Logger
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *program) Start(s service.Service) error {
	store, err := agent.NewStore(p.opt.dataDir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel, p.done = cancel, make(chan struct{})
	a := &agent.Agent{Store: store, Log: p.log, DiscoveryPort: p.opt.discoveryPort, FilesDir: p.opt.filesDir}
	go func() {
		defer close(p.done)
		a.Run(ctx)
	}()
	return nil
}

func (p *program) Stop(s service.Service) error {
	if p.cancel != nil {
		p.cancel()
		<-p.done
	}
	return nil
}

func main() {
	agent.AgentVersion = version
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	if cmd == "version" {
		fmt.Println(version)
		return nil
	}
	if cmd == "session-helper" {
		return runSessionHelper()
	}
	if cmd == "selftest" {
		return runSelftest(args)
	}
	if cmd == "help" {
		fmt.Printf(usage, version, platform.DefaultAgentDataDir(), discovery.DefaultPort)
		return nil
	}
	opt := parseFlags(cmd, args)

	// Under a Windows service stderr goes nowhere: the file is the only record.
	log, logFile, logErr := logging.Setup(filepath.Join(opt.dataDir, "logs"), "agent", opt.verbose)
	defer logFile.Close()
	if logErr != nil && cmd == "run" {
		log.Warn("logging to stderr only", "err", logErr)
	}

	if cmd == "stop" || cmd == "uninstall" {
		if err := checkStopCode(opt.dataDir); err != nil {
			return err
		}
	}

	prg := &program{opt: opt, log: log}
	svcArgs := []string{"run", "--data-dir", opt.dataDir, "--discovery-port", fmt.Sprint(opt.discoveryPort)}
	if opt.filesDir != "" {
		svcArgs = append(svcArgs, "--files-dir", opt.filesDir)
	}
	svc, err := service.New(prg, &service.Config{
		Name:        "proctornode-agent",
		DisplayName: "ProctorNode Agent",
		Description: "ProctorNode client agent: monitoring and management for the local operator console.",
		Arguments:   svcArgs,
		Option: service.KeyValue{
			"Restart":                "always", // systemd
			"OnFailure":              "restart",
			"OnFailureDelayDuration": "5s", // Windows recovery action
		},
	})
	if err != nil {
		return err
	}

	switch cmd {
	case "run":
		if err := saveSettings(opt); err != nil {
			return err
		}
		if service.Interactive() {
			log.Info("running in foreground; press Ctrl+C to stop")
		}
		return svc.Run()
	case "install":
		if err := saveSettings(opt); err != nil {
			return err
		}
		if err := svc.Install(); err != nil {
			return fmt.Errorf("install service (needs root/Administrator): %w", err)
		}
		if err := svc.Start(); err != nil {
			return fmt.Errorf("service installed but failed to start: %w", err)
		}
		fmt.Println("ProctorNode Agent installed and started.")
		return nil
	case "uninstall":
		svc.Stop()
		// Also when the service was already dead and could not clean up itself.
		if _, err := platform.SystemWebPolicy().Set(nil, nil); err != nil {
			fmt.Fprintln(os.Stderr, "warning: websites may still be blocked:", err)
		}
		if err := svc.Uninstall(); err != nil {
			return err
		}
		fmt.Println("ProctorNode Agent uninstalled. State kept in", opt.dataDir)
		return nil
	case "start":
		return svc.Start()
	case "stop":
		return svc.Stop()
	case "status":
		st, err := svc.Status()
		if err != nil {
			return err
		}
		fmt.Println(map[service.Status]string{
			service.StatusRunning: "running", service.StatusStopped: "stopped",
		}[st])
		return nil
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// checkStopCode asks for the code the console shows operators in Settings.
// It keeps users from stopping the agent with its own command; someone with
// administrator rights can still stop the service through the OS.
func checkStopCode(dataDir string) error {
	var need []agent.State
	// The default directory too, or an empty --data-dir would skip the code.
	for _, dir := range []string{dataDir, platform.DefaultAgentDataDir()} {
		store, err := agent.NewStore(dir)
		if err != nil {
			return err
		}
		st, err := store.Load()
		if err != nil {
			return fmt.Errorf("read agent settings (run as root/Administrator): %w", err)
		}
		if st.StopHash != "" {
			need = append(need, st)
		}
	}
	if len(need) == 0 {
		return nil
	}
	fmt.Fprint(os.Stderr, "Stop code (ask the operator; it is in the console under Settings): ")
	var code string
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		b, err := term.ReadPassword(fd) // hidden: the code works on every PC
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		code = string(b)
	} else {
		code, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	for _, st := range need {
		if !st.StopAllowed(code) {
			return errors.New("wrong stop code; the agent keeps running")
		}
	}
	return nil
}

// saveSettings stores flags given on the command line into agent.json, so the
// installed service runs with only --data-dir. Changing the server or
// fingerprint resets the device identity, because it belongs to the old console.
func saveSettings(o options) error {
	if o.token != "" {
		fmt.Fprintln(os.Stderr, "note: --enroll-token is no longer needed and is ignored; approve this device in the console")
	}
	if o.server == "" && o.fingerprint == "" {
		return nil
	}
	if o.server != "" && !strings.HasPrefix(o.server, "https://") && !strings.HasPrefix(o.server, "http://") {
		return errors.New("--server must start with https:// (or http:// for an --insecure-dev console)")
	}
	store, err := agent.NewStore(o.dataDir)
	if err != nil {
		return err
	}
	_, err = store.Update(func(s *agent.State) {
		if o.server != "" && o.server != s.ServerURL {
			s.ServerURL = strings.TrimRight(o.server, "/")
			s.DeviceID, s.DeviceToken, s.Fingerprint = "", "", ""
			s.Policy = protocol.Policy{}
		}
		if o.fingerprint != "" && o.fingerprint != s.Fingerprint {
			s.Fingerprint = o.fingerprint
			s.DeviceID, s.DeviceToken = "", ""
			s.Policy = protocol.Policy{}
		}
	})
	return err
}

// runSessionHelper is started by the agent service inside the user's desktop
// session; it is not meant to be run by hand.
func runSessionHelper() error {
	d, err := platform.NewDesktop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "session-helper: desktop unavailable:", err)
		d = platform.NoDesktop()
	}
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	return agent.RunSessionHelper(os.Stdin, os.Stdout, d, name)
}
