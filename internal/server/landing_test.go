package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLandingPage(t *testing.T) {
	h := newHarness(t)
	h.srv.WebFS = fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>SPA</title>")}}
	h.srv.Info.Version = "1.2.3"
	h.srv.Info.Fingerprint = "AB:CD"
	h.srv.Info.SPKIPin = "cGlu"
	ts := httptest.NewServer(h.srv.Handler()) // rebuilt: the static route depends on WebFS
	defer ts.Close()

	get := func(c *http.Client, path string) (*http.Response, string) {
		t.Helper()
		resp, err := c.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	// Anonymous visitor: the landing page with this console's setup lines.
	resp, body := get(http.DefaultClient, "/")
	if resp.StatusCode != 200 || !strings.Contains(body, "ProctorNode") {
		t.Fatalf("landing: %d", resp.StatusCode)
	}
	for _, want := range []string{
		ts.URL + "/install/linux.sh", ts.URL + "/install/windows.ps1", "sha256//cGlu",
		"AB:CD", "Version 1.2.3", `href="/login"`, `href="/brand/landing.css"`,
		`id="stop"`, "proctornode-agent stop</pre>", "proctornode-agent.exe\" stop</pre>", "proctornode-agent uninstall &amp;&amp;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing lacks %q", want)
		}
	}
	if strings.Contains(body, "<title>SPA</title>") {
		t.Error("anonymous visitor got the operator UI")
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	if strings.Contains(body, " style=") || strings.Contains(body, "<script>") {
		t.Error("landing has inline style or script, which the CSP blocks")
	}

	// /login always serves the operator UI.
	if _, body := get(http.DefaultClient, "/login"); !strings.Contains(body, "<title>SPA</title>") {
		t.Errorf("/login: %s", body)
	}

	// Signed-in operator: "/" is the operator UI.
	h.login()
	if _, body := get(h.c, "/"); !strings.Contains(body, "<title>SPA</title>") {
		t.Errorf("signed-in /: %.80s", body)
	}

	// Brand assets.
	for path, ctype := range map[string]string{
		"/brand/landing.css":               "text/css",
		"/brand/obsidian-tokens.css":       "text/css",
		"/brand/theme.js":                  "javascript",
		"/brand/logo.svg":                  "image/svg+xml",
		"/brand/icons.svg":                 "image/svg+xml",
		"/brand/fonts/InterVariable.woff2": "font/woff2",
		"/brand/manifest.json":             "application/json",
		"/brand/icon-192.png":              "image/png",
		"/brand/icon-512.png":              "image/png",
		"/brand/icon-maskable-512.png":     "image/png",
		"/brand/apple-touch-icon.png":      "image/png",
	} {
		resp, _ := get(http.DefaultClient, path)
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), ctype) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	for _, p := range []string{"/brand/landing.html.tmpl", "/brand/", "/brand/fonts/"} {
		if resp, _ := get(http.DefaultClient, p); resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestLandingBadHostHasNoCommands(t *testing.T) {
	h := newHarness(t)
	req, _ := http.NewRequest("GET", h.ts.URL+"/", nil)
	req.Host = "evil'$(id)"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return // client refused the header: fine
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), "install/linux.sh") || strings.Contains(string(b), "$(id)") {
		t.Fatal("a bad Host header was rendered into setup commands")
	}
}
