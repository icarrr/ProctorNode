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
	"time"

	"golang.org/x/term"

	"github.com/icarrr/proctornode/internal/audit"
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
  proctornode-console token create [flags]     create an agent enrollment token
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
	case "token":
		return cmdToken(args)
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
		WebFS: webFS,
		Log:   log,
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
		if _, err := app.Auth.CreateUser(ctx, name, pw); err != nil {
			return err
		}
		app.Audit.Record(ctx, "cli", audit.ActionCreateUser, name, "", "")
		fmt.Printf("Created operator %q\n", name)
		return nil
	}
	if err := app.Auth.SetPassword(ctx, name, pw); err != nil {
		return err
	}
	app.Audit.Record(ctx, "cli", audit.ActionChangePassword, name, "", "")
	if name == "admin" {
		app.RemoveInitialPasswordFile()
	}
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

func cmdToken(args []string) error {
	if len(args) < 1 || args[0] != "create" {
		return errors.New("usage: proctornode-console token create [--label L] [--ttl-hours N] [--server URL] [--data-dir DIR]")
	}
	fset := flag.NewFlagSet("token", flag.ExitOnError)
	dataDir := dataDirFlag(fset)
	label := fset.String("label", "", "label shown in the console, e.g. Room A")
	ttl := fset.Int("ttl-hours", 0, "expiry in hours (0 = never)")
	serverURL := fset.String("server", "", "console URL clients should use in the setup commands (default: first LAN address)")
	fset.Parse(args[1:])

	app, err := console.Open(*dataDir)
	if err != nil {
		return err
	}
	defer app.Close()
	ctx := context.Background()
	token, rec, err := app.Auth.CreateEnrollmentToken(ctx, *label, time.Duration(*ttl)*time.Hour)
	if err != nil {
		return err
	}
	app.Audit.Record(ctx, "cli", audit.ActionCreateEnrollToken, rec.Label, fmt.Sprintf("id=%d ttl_hours=%d", rec.ID, *ttl), "")
	fmt.Println(token)

	url, fp, pin, err := app.SetupURL()
	if err != nil {
		return fmt.Errorf("token created, but reading the certificate failed: %w", err)
	}
	if *serverURL != "" {
		url = *serverURL
	}
	// stdout stays just the token, so TOKEN=$(… token create) keeps working.
	c := server.BuildSetupCommands(url, token, fp, pin)
	fmt.Fprintf(os.Stderr, "\nSet up a client with one line (agent binaries must sit next to the console, or in --agents-dir):\n\n")
	fmt.Fprintf(os.Stderr, "Linux (root):\n  %s\n\n", c.Linux)
	fmt.Fprintf(os.Stderr, "Windows (Administrator PowerShell):\n  %s\n", c.Windows)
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
