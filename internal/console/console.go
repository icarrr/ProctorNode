package console

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/discovery"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/server"
	"github.com/icarrr/proctornode/internal/tlspin"
)

// App is an opened console data directory.
type App struct {
	Paths  Paths
	Config Config
	DB     *sql.DB
	Auth   *auth.Service
	Audit  *audit.Log
	Store  *device.Store
}

// Open prepares the data directory, config and database.
func Open(dataDir string) (*App, error) {
	paths, err := Layout(dataDir)
	if err != nil {
		return nil, err
	}
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return nil, err
	}
	db, err := database.Open(paths.DB)
	if err != nil {
		return nil, err
	}
	return &App{
		Paths: paths, Config: cfg, DB: db,
		Auth: auth.New(db), Audit: audit.New(db), Store: device.NewStore(db),
	}, nil
}

func (a *App) Close() error { return a.DB.Close() }

// EnsureAdmin creates an "admin" account with a random password when no
// operator exists yet, and returns that password ("" if nothing was created).
func (a *App) EnsureAdmin(ctx context.Context) (string, error) {
	n, err := a.Auth.CountUsers(ctx)
	if err != nil || n > 0 {
		return "", err
	}
	pw := auth.NewToken()[:16]
	if _, err := a.Auth.CreateUser(ctx, "admin", pw, auth.RoleAdmin); err != nil {
		return "", err
	}
	// The terminal output is easy to lose (services, closed windows), so the
	// password is also kept in an owner-only file until it is changed.
	content := "ProctorNode console — first-run operator account\n" +
		"username: admin\n" +
		"password: " + pw + "\n\n" +
		"Change it in Settings → Your password, or: proctornode-console user passwd admin\n" +
		"This file is deleted automatically once the password has been changed.\n"
	if err := os.WriteFile(a.InitialPasswordFile(), []byte(content), 0o600); err != nil {
		return pw, fmt.Errorf("admin created, but saving %s failed: %w", a.InitialPasswordFile(), err)
	}
	return pw, nil
}

// InitialPasswordFile is where the first-run admin password is kept.
func (a *App) InitialPasswordFile() string {
	return filepath.Join(a.Paths.Root, "initial-admin-password.txt")
}

// RemoveInitialPasswordFile deletes the first-run password file.
func (a *App) RemoveInitialPasswordFile() {
	os.Remove(a.InitialPasswordFile())
}

// CleanupInitialPassword removes the first-run password file once that
// password logs in no operator any more: changed, reset, or changed while the
// console was down. Accounts can be renamed, so every operator is checked,
// not just "admin".
func (a *App) CleanupInitialPassword(ctx context.Context) {
	b, err := os.ReadFile(a.InitialPasswordFile())
	if err != nil {
		return
	}
	users, err := a.Auth.ListUsers(ctx)
	if err != nil {
		return // keep the file rather than lose the only copy
	}
	for _, line := range strings.Split(string(b), "\n") {
		if pw, ok := strings.CutPrefix(line, "password: "); ok {
			for _, u := range users {
				if a.Auth.CheckPassword(ctx, u.Username, pw) {
					return // still valid: keep it
				}
			}
		}
	}
	a.RemoveInitialPasswordFile()
}

// ServeOptions are runtime inputs to Serve.
type ServeOptions struct {
	WebFS fs.FS
	// ExtensionFS is the ChromeOS agent extension handed out to Chromebooks.
	ExtensionFS fs.FS
	Log         *slog.Logger
	Banner      func(info server.Info) // printed once listeners are up
	// LocalUI adds a plain-HTTP listener on 127.0.0.1 for the desktop app's
	// webview, which cannot accept the self-signed certificate. Loopback
	// traffic never leaves the machine; the URL is in Info.LocalURL.
	LocalUI bool
}

// Serve runs the console until ctx ends.
func (a *App) Serve(ctx context.Context, opt ServeOptions) error {
	log := opt.Log
	cfg := a.Config

	var tlsCfg *tls.Config
	fingerprint, spkiPin := "", ""
	if !cfg.InsecureDev {
		cert, err := loadOrCreateCert(a.Paths.Certs)
		if err != nil {
			return err
		}
		if fingerprint, err = tlspin.FromCert(cert); err != nil {
			return err
		}
		if spkiPin, err = tlspin.SPKIPin(cert.Certificate[0]); err != nil {
			return err
		}
		tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	scheme := "https"
	if tlsCfg == nil {
		scheme = "http"
	} else {
		ln = tls.NewListener(ln, tlsCfg)
	}

	liveURLs := func() []string {
		urls := []string{fmt.Sprintf("%s://localhost:%d", scheme, port)}
		for _, ip := range localIPs() {
			urls = append(urls, fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(ip.String(), strconv.Itoa(port))))
		}
		return urls
	}
	info := server.Info{Version: server.Version, Fingerprint: fingerprint, SPKIPin: spkiPin, URLs: liveURLs(), PublicURL: cfg.PublicURL}

	// Plain-HTTP listener: unmanaged Chromebooks connect to it, because a
	// browser cannot pin the self-signed certificate (see server.PlainHandler).
	if tlsCfg == nil {
		info.PlainPort = port
	} else if cfg.RedirectListen != "" {
		if _, p, err := net.SplitHostPort(cfg.RedirectListen); err == nil {
			info.PlainPort, _ = strconv.Atoi(p)
		}
	}

	srv := server.New(server.Server{
		Auth: a.Auth, Audit: a.Audit, Devices: a.Store, Registry: device.NewRegistry(),
		Files: filetransfer.New(a.DB, a.Paths.Files),
		Exams: exam.New(a.DB),
		WebFS: opt.WebFS, Info: info, LiveURLs: liveURLs, Log: log, AgentsDir: cfg.ResolveAgentsDir(),
		ExtensionFS:          opt.ExtensionFS,
		OnCredentialsChanged: func() { a.CleanupInitialPassword(context.Background()) },
	})
	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug), // TLS handshake noise from browsers
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 3)

	go srv.Run(ctx)
	go a.backupLoop(ctx, log)
	go func() { errc <- httpSrv.Serve(ln) }()

	var local *http.Server
	if opt.LocalUI {
		lln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return fmt.Errorf("listen for the desktop window: %w", err)
		}
		info.LocalURL = "http://" + lln.Addr().String()
		local = &http.Server{Handler: httpSrv.Handler, ReadHeaderTimeout: 10 * time.Second}
		go func() { errc <- local.Serve(lln) }()
	}

	var redirect *http.Server
	if tlsCfg != nil && cfg.RedirectListen != "" {
		redirect = &http.Server{Addr: cfg.RedirectListen, Handler: srv.PlainHandler(redirectHandler(port)), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := redirect.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Warn("HTTP redirect listener disabled", "addr", cfg.RedirectListen, "err", err)
			}
		}()
	}
	if cfg.DiscoveryPort > 0 {
		go func() {
			b := discovery.Beacon{Scheme: scheme, Port: port, Fingerprint: fingerprint}
			if err := discovery.Broadcast(ctx, cfg.DiscoveryPort, b, 3*time.Second, log); err != nil {
				log.Warn("discovery disabled", "err", err)
			}
		}()
	}
	if opt.Banner != nil {
		opt.Banner(info)
	}

	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	if redirect != nil {
		redirect.Shutdown(shutdownCtx)
	}
	if local != nil {
		local.Shutdown(shutdownCtx)
		local.Close()
	}
	// WebSockets are hijacked and not tracked by Shutdown; Close ends them.
	httpSrv.Shutdown(shutdownCtx)
	httpSrv.Close()
	return nil
}

// redirectHandler sends plain-HTTP visitors to the HTTPS port on the same host.
func redirectHandler(httpsPort int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		target := "https://" + net.JoinHostPort(host, strconv.Itoa(httpsPort)) + r.URL.RequestURI()
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	})
}

// backupLoop keeps a daily copy of the database in <data>/backups (7 kept).
func (a *App) backupLoop(ctx context.Context, log *slog.Logger) {
	const every, keep = 24 * time.Hour, 7
	check := func() {
		if age, ok := database.LatestBackupAge(a.Paths.Backups, time.Now()); ok && age < every {
			return
		}
		path, err := database.RotateBackup(ctx, a.DB, a.Paths.Backups, keep, time.Now())
		if err != nil {
			log.Error("database backup failed", "err", err)
			return
		}
		log.Info("database backed up", "path", path)
	}
	check()
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

// SetupURL returns the console's certificate fingerprint and SPKI pin (both
// "" in insecure-dev mode) and a best-guess client-facing URL (first LAN IP
// and the configured port), for printing setup commands from the CLI.
func (a *App) SetupURL() (url, fingerprint, pin string, err error) {
	scheme := "https"
	if a.Config.InsecureDev {
		scheme = "http"
	} else {
		cert, err := loadOrCreateCert(a.Paths.Certs)
		if err != nil {
			return "", "", "", err
		}
		if fingerprint, err = tlspin.FromCert(cert); err != nil {
			return "", "", "", err
		}
		if pin, err = tlspin.SPKIPin(cert.Certificate[0]); err != nil {
			return "", "", "", err
		}
	}
	_, port, _ := net.SplitHostPort(a.Config.Listen)
	host := "localhost"
	if ips := localIPs(); len(ips) > 0 {
		host = ips[0].String()
	}
	return fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, port)), fingerprint, pin, nil
}
