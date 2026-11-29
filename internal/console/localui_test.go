package console

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/server"
)

// LocalUI must serve the UI over plain HTTP on loopback only.
func TestServeLocalUI(t *testing.T) {
	app, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	app.Config.Listen, app.Config.RedirectListen, app.Config.DiscoveryPort = "127.0.0.1:0", "", 0

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- app.Serve(ctx, ServeOptions{
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)), LocalUI: true,
			Banner: func(i server.Info) { got <- i.LocalURL },
		})
	}()
	var u string
	select {
	case u = <-got:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("console did not start")
	}
	if !strings.HasPrefix(u, "http://127.0.0.1:") {
		t.Fatalf("LocalURL %q, want loopback plain HTTP", u)
	}
	resp, err := http.Get(u + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
