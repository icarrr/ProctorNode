//go:build desktop

// Command proctornode-desktop runs the console with its operator UI in a
// native window, for operators who don't want a terminal. It is the only
// CGO build (webview); servers keep using the CGO-free proctornode-console.
package main

import (
	"context"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	webview "github.com/webview/webview_go"

	"github.com/icarrr/proctornode/extension"
	"github.com/icarrr/proctornode/internal/console"
	"github.com/icarrr/proctornode/internal/logging"
	"github.com/icarrr/proctornode/internal/server"
	"github.com/icarrr/proctornode/web"
)

var version = "dev" // set with -ldflags "-X main.version=…"

// The native UI loop must own the main OS thread (required on macOS).
func init() { runtime.LockOSThread() }

func main() {
	server.Version = version
	dataDir := flag.String("data-dir", defaultDataDir(), "data directory")
	flag.Parse()
	w := webview.New(false)
	defer w.Destroy()
	w.SetTitle("ProctorNode Console")
	w.SetSize(1280, 820, webview.HintNone)
	w.SetHtml(page("Starting the console…", ""))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := serve(ctx, w, *dataDir); err != nil && ctx.Err() == nil {
			slog.Error("console stopped", "err", err)
			msg := html.EscapeString(err.Error())
			w.Dispatch(func() {
				w.SetHtml(page("The console could not start", "<pre>"+msg+"</pre><p>Close this window and try again. Details are in the log folder.</p>"))
			})
		}
	}()
	// Logout/shutdown signals close the window, so the same graceful path runs.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; w.Terminate() }()
	w.Run() // returns when the window is closed
	cancel()
	<-done // graceful shutdown of listeners and database
}

func serve(ctx context.Context, w webview.WebView, dataDir string) error {
	app, err := console.Open(dataDir)
	if err != nil {
		return err
	}
	defer app.Close()

	log, logFile, logErr := logging.Setup(app.Paths.Logs, "console", app.Config.LogLevel == "debug")
	defer logFile.Close()
	slog.SetDefault(log)
	if logErr != nil {
		log.Warn("logging to stderr only", "err", logErr)
	}
	if app.Config.AgentsDir == "" {
		app.Config.AgentsDir = agentsDirBesideApp()
	}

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
		WebFS: webFS, ExtensionFS: extension.Files, Log: log, LocalUI: true,
		Banner: func(info server.Info) {
			login := info.LocalURL + "/login"
			w.Dispatch(func() {
				if pw == "" {
					w.Navigate(login)
					return
				}
				w.SetHtml(page("First run: operator account created", fmt.Sprintf(
					`<p>Username: <code>admin</code><br>Password: <code>%s</code></p>
<p>Write it down. It is also saved in <code>%s</code> until you change it in Settings → Your password.</p>
<p><a class="btn" href="%s">Continue to sign in</a></p>`,
					html.EscapeString(pw), html.EscapeString(app.InitialPasswordFile()), html.EscapeString(login))))
			})
			log.Info("console ready", "urls", info.URLs, "fingerprint", info.Fingerprint)
		},
	})
}

// defaultDataDir is ~/.proctornode on every OS, separate from the CLI
// console's per-OS config folder.
func defaultDataDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".proctornode")
	}
	return console.DefaultDataDir()
}

// agentsDirBesideApp returns the folder holding ProctorNode.app when running
// from a macOS bundle, where the agent binaries sit next to the .app rather
// than inside Contents/MacOS. Elsewhere "" keeps the default (the exe's dir).
func agentsDirBesideApp() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if i := strings.Index(exe, ".app"+string(filepath.Separator)+"Contents"); i >= 0 {
		return filepath.Dir(exe[:i+len(".app")])
	}
	return ""
}

func page(title, body string) string {
	return `<!doctype html><meta charset="utf-8"><style>
body{font:15px/1.5 system-ui,sans-serif;margin:0;display:grid;place-items:center;min-height:100vh;background:#f6f6f4;color:#1a1a1a}
main{max-width:34rem;padding:2rem}code,pre{background:#e9e9e4;padding:.1rem .35rem;border-radius:4px;white-space:pre-wrap}
.btn{display:inline-block;background:#1a1a1a;color:#fff;padding:.55rem 1rem;border-radius:6px;text-decoration:none}
@media(prefers-color-scheme:dark){body{background:#151515;color:#eee}code,pre{background:#2a2a2a}.btn{background:#eee;color:#111}}
</style><main><h1>` + html.EscapeString(title) + `</h1>` + body + `</main>`
}
