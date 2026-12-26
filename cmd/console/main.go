// Command proctornode-console runs the operator console: local server, web UI,
// WebSocket hub and SQLite database in one binary (PRD §3).
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/icarrr/proctornode/extension"
	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/console"
	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/logging"
	"github.com/icarrr/proctornode/internal/server"
	"github.com/icarrr/proctornode/web"
)

var version = "dev" // set with -ldflags "-X main.version=…"

const usage = `ProctorNode Console %s

Usage:
  proctornode-console [serve] [flags]          run the console (default)
  proctornode-console user add <name>          create an operator account
  proctornode-console user passwd <name>       change an operator's password
  proctornode-console setup-commands [flags]   print the one-line agent setup for clients
  proctornode-console backup --out FILE        copy the database (safe while running)
  proctornode-console version

Common flags:
  --data-dir DIR   data directory (default %s)
`

func main() {
	server.Version = version
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return cmdServe(args)
	case "user":
		return cmdUser(args)
	case "setup-commands":
		return cmdSetupCommands(args)
	case "backup":
		return cmdBackup(args)
	case "version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Printf(usage, version, console.DefaultDataDir())
		return nil
	}
	fmt.Fprintf(os.Stderr, usage, version, console.DefaultDataDir())
	return fmt.Errorf("unknown command %q", cmd)
}

func dataDirFlag(fs *flag.FlagSet) *string {
	return fs.String("data-dir", console.DefaultDataDir(), "data directory")
}

func cmdServe(args []string) error {
	fset := flag.NewFlagSet("serve", flag.ExitOnError)
	dataDir := dataDirFlag(fset)
	listen := fset.String("listen", "", "listen address, overrides config (e.g. :8443)")
	insecure := fset.Bool("insecure-dev", false, "serve plain HTTP without TLS (development only)")
	verbose := fset.Bool("v", false, "debug logging")
	agentsDir := fset.String("agents-dir", "", "directory with agent binaries for one-line setup, overrides config (default: next to this executable)")
	fset.Parse(args)

	app, err := console.Open(*dataDir)
	if err != nil {
		return err
	}
	defer app.Close()

	log, logFile, logErr := logging.Setup(app.Paths.Logs, "console", *verbose || app.Config.LogLevel == "debug")
	defer logFile.Close()
	slog.SetDefault(log)
	if logErr != nil {
		log.Warn("logging to stderr only", "err", logErr)
	}
	if *listen != "" {
		app.Config.Listen = *listen
	}
	if *agentsDir != "" {
		app.Config.AgentsDir = *agentsDir
	}
	if *insecure {
		app.Config.InsecureDev = true
		if *listen == "" {
			app.Config.Listen = ":8080"
		}
		app.Config.RedirectListen = ""
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app.CleanupInitialPassword(ctx)
	pw, err := app.EnsureAdmin(ctx)
	if err != nil && pw == "" {
		return err
	}
	if err != nil {
		log.Warn("first-run password not saved to file", "err", err)
	}

	var webFS fs.FS
	if sub, err := fs.Sub(web.Dist, "dist"); err == nil {
		webFS = sub
	}

	return app.Serve(ctx, console.ServeOptions{
		WebFS:       webFS,
		ExtensionFS: extension.Files,
		Log:         log,
		Banner: func(info server.Info) {
			fmt.Printf("\nProctorNode Console %s\n", version)
			fmt.Printf("Data directory: %s\n\n", app.Paths.Root)
			fmt.Println("Open in a browser:")
			for _, u := range info.URLs {
				fmt.Println("  " + u)
			}
			if info.Fingerprint != "" {
				fmt.Printf("\nCertificate fingerprint (give this to agents with --fingerprint):\n  %s\n", info.Fingerprint)
			} else {
				fmt.Println("\nWARNING: plain HTTP (--insecure-dev). Passwords and device tokens are not encrypted.")
			}
			if pw != "" {
				fmt.Printf("\nFirst run: created operator account\n  username: admin\n  password: %s\n  (also saved in %s until you change it)\nChange it in Settings → Your password, or: proctornode-console user passwd admin\n", pw, app.InitialPasswordFile())
			}
			fmt.Println()
		},
	})
}

func cmdUser(args []string) error {
	if len(args) < 2 || (args[0] != "add" && args[0] != "passwd") {
		return errors.New("usage: proctornode-console user add|passwd <name> [--data-dir DIR] [--password PW]")
	}
	sub, name := args[0], args[1]
	fset := flag.NewFlagSet("user", flag.ExitOnError)
	dataDir := dataDirFlag(fset)
	password := fset.String("password", "", "password (prompted if omitted)")
	fset.Parse(args[2:])

	app, err := console.Open(*dataDir)
	if err != nil {
		return err
	}
	defer app.Close()

	pw := *password
	if pw == "" {
		if pw, err = promptPassword(); err != nil {
			return err
		}
	}
	ctx := context.Background()
	if sub == "add" {
		if _, err := app.Auth.CreateUser(ctx, name, pw, auth.RoleAdmin); err != nil {
			return err
		}
		app.Audit.Record(ctx, "cli", audit.ActionCreateUser, name, "role "+auth.RoleAdmin, "")
		fmt.Printf("Created operator %q\n", name)
		return nil
	}
	if err := app.Auth.SetPassword(ctx, name, pw); err != nil {
		return err
	}
	app.Audit.Record(ctx, "cli", audit.ActionChangePassword, name, "", "")
	app.CleanupInitialPassword(ctx) // drops the first-run password file once it stops working
	fmt.Printf("Password changed for %q\n", name)
	return nil
}

func promptPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		return strings.TrimRight(line, "\r\n"), err
	}
	fmt.Print("Password: ")
	a, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}
	fmt.Print("Repeat password: ")
	b, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		return "", err
	}
	if string(a) != string(b) {
		return "", errors.New("passwords do not match")
	}
	return string(a), nil
}

// cmdSetupCommands prints the one-liners that install the agent on a client.
// No token is involved: the device registers as pending and an operator
// approves it in the console.
func cmdSetupCommands(args []string) error {
	fset := flag.NewFlagSet("setup-commands", flag.ExitOnError)
	dataDir := dataDirFlag(fset)
	serverURL := fset.String("server", "", "console URL clients should use (default: first LAN address)")
	fset.Parse(args)

	app, err := console.Open(*dataDir)
	if err != nil {
		return err
	}
	defer app.Close()
	url, fp, pin, err := app.SetupURL()
	if err != nil {
		return fmt.Errorf("read the certificate: %w", err)
	}
	if *serverURL != "" {
		url = *serverURL
	}
	c := server.BuildSetupCommands(url, fp, pin)
	fmt.Println("Set up a client with one line (agent binaries must sit next to the console, or in --agents-dir).")
	fmt.Println("The device then waits as pending until you approve it in the console.")
	fmt.Printf("\nLinux (root):\n  %s\n\n", c.Linux)
	fmt.Printf("Windows (Administrator PowerShell):\n  %s\n", c.Windows)
	fmt.Println("\nWindows 7 / 8.1: copy the separate line from Settings -> Add devices in the console (it carries the agent checksums).")
	return nil
}

// cmdBackup writes a consistent copy of the database. The console keeps a
// daily copy in <data-dir>/backups as well. To restore: stop the console and
// replace proctornode.db with the backup file.
func cmdBackup(args []string) error {
	fset := flag.NewFlagSet("backup", flag.ExitOnError)
	dataDir := dataDirFlag(fset)
	out := fset.String("out", "", "destination file (must not exist)")
	fset.Parse(args)
	if *out == "" {
		return errors.New("usage: proctornode-console backup --out FILE [--data-dir DIR]")
	}
	app, err := console.Open(*dataDir)
	if err != nil {
		return err
	}
	defer app.Close()
	if err := database.Backup(context.Background(), app.DB, *out); err != nil {
		return err
	}
	fmt.Println("Database copied to", *out)
	return nil
}
