package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
)

// Chromebook setup without Google Admin: the person at the Chromebook opens
// http://<console>:8080/chromebook, downloads a zip with the extension and a
// config.json holding the console URL, and loads it with Developer mode →
// Load unpacked. A browser cannot pin the console's self-signed certificate,
// so unmanaged Chromebooks talk plain HTTP to the :8080 listener, which serves
// only this page, the zip and the agent endpoints (see PlainHandler).

// chromebookZipFolder is the folder the zip extracts to.
const chromebookZipFolder = "proctornode-agent"

type zipCache struct {
	mu sync.Mutex
	m  map[string][]byte // host → zip
}

// chromebookZip returns the extension, preconfigured for server, as a zip.
// The output is deterministic: sorted entries, fixed timestamps.
func chromebookZip(files fs.FS, server string) ([]byte, error) {
	var paths []string
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			paths = append(paths, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	cfg, _ := json.MarshalIndent(map[string]string{"server_url": server}, "", "  ")
	contents := map[string][]byte{"config.json": append(cfg, '\n')}
	for _, p := range paths {
		b, err := fs.ReadFile(files, p)
		if err != nil {
			return nil, err
		}
		contents[p] = b
	}
	names := make([]string, 0, len(contents))
	for n := range contents {
		names = append(names, n)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mod := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, n := range names {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: chromebookZipFolder + "/" + n, Method: zip.Deflate, Modified: mod})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(contents[n]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// plainServerURL is the plain-HTTP console URL as this request reached it.
func plainServerURL(r *http.Request) (string, bool) {
	if !validHost.MatchString(r.Host) {
		return "", false
	}
	return "http://" + r.Host, true
}

// toPlainListener redirects a Chromebook setup request that arrived over
// HTTPS to the plain-HTTP listener, whose address the extension must use.
// It reports whether it handled the request.
func (s *Server) toPlainListener(w http.ResponseWriter, r *http.Request) bool {
	if r.TLS == nil {
		return false
	}
	if s.Info.PlainPort == 0 || !validHost.MatchString(r.Host) {
		http.Error(w, "Chromebook setup needs the console's plain-HTTP listener (redirect_listen), which is disabled\n", http.StatusNotFound)
		return true
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	host = strings.Trim(host, "[]")
	http.Redirect(w, r, "http://"+net.JoinHostPort(host, strconv.Itoa(s.Info.PlainPort))+r.URL.Path, http.StatusTemporaryRedirect)
	return true
}

func (s *Server) handleChromebookZip(w http.ResponseWriter, r *http.Request) {
	if s.toPlainListener(w, r) {
		return
	}
	if s.ExtensionFS == nil {
		http.Error(w, "this console has no Chromebook agent built in\n", http.StatusNotFound)
		return
	}
	server, ok := plainServerURL(r)
	if !ok {
		http.Error(w, "invalid Host header\n", http.StatusBadRequest)
		return
	}
	s.zips.mu.Lock()
	b, cached := s.zips.m[server]
	s.zips.mu.Unlock()
	if !cached {
		var err error
		if b, err = chromebookZip(s.ExtensionFS, server); err != nil {
			s.Log.Error("build chromebook zip", "err", err)
			http.Error(w, "internal error\n", http.StatusInternalServerError)
			return
		}
		s.zips.mu.Lock()
		if len(s.zips.m) > 32 { // many Host spellings: don't grow forever
			s.zips.m = map[string][]byte{}
		}
		s.zips.m[server] = b
		s.zips.mu.Unlock()
	}
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionInstallScript, "chromebook", "ip="+clientIP(r), "")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="proctornode-chromebook.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

var chromebookPage = template.Must(template.New("chromebook").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ProctorNode – Chromebook setup</title>
<link rel="icon" href="/brand/logo.svg" type="image/svg+xml">
<script src="/brand/theme.js"></script>
<link rel="stylesheet" href="/brand/obsidian-tokens.css">
<link rel="stylesheet" href="/brand/fonts.css">
<link rel="stylesheet" href="/brand/setup.css">
<script src="/brand/theme-toggle.js" defer></script>
</head>
<body>
<main>
  <div class="top">
    <span class="brand"><img src="/brand/logo.svg" alt="" width="30" height="30">ProctorNode</span>
    <button type="button" class="icon-btn" data-theme-toggle hidden><svg aria-hidden="true"><use href="/brand/icons.svg#moon"/></svg></button>
  </div>
  <div class="card">
    <h1>Set up this Chromebook</h1>
    <p class="lead">Installs the ProctorNode agent for the console at <strong>{{.Server}}</strong>.</p>
    <ol>
      <li><a class="btn" href="/install/chromebook.zip" download>Download agent</a></li>
      <li>Open the <strong>Files</strong> app, right-click <code>proctornode-chromebook.zip</code> and choose <strong>Extract all</strong>.</li>
      <li>Open <code>chrome://extensions</code> in a new tab (copy it into the address bar) and turn on <strong>Developer mode</strong> in the top-right corner.</li>
      <li>Click <strong>Load unpacked</strong> and choose the extracted <code>{{.Folder}}</code> folder.</li>
      <li>Done. Ask your teacher to approve this Chromebook in the console.</li>
    </ol>
    <p class="note">Keep the extracted folder: Chrome runs the agent from it. If Developer mode is greyed out, this Chromebook is managed by your school; ask the administrator to install ProctorNode through Google Admin instead.</p>
  </div>
</main>
</body>
</html>
`))

func (s *Server) handleChromebookPage(w http.ResponseWriter, r *http.Request) {
	if s.toPlainListener(w, r) {
		return
	}
	server, ok := plainServerURL(r)
	if !ok {
		http.Error(w, "invalid Host header\n", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	chromebookPage.Execute(w, map[string]string{"Server": server, "Folder": chromebookZipFolder})
}

// PlainHandler is the handler for the plain-HTTP listener (:8080) next to the
// HTTPS console. It serves only what an unmanaged Chromebook needs (the setup
// page and its public /brand/ assets, the preconfigured extension and the
// agent endpoints) and hands
// everything else to redirect, so the operator UI and API stay HTTPS-only.
func (s *Server) PlainHandler(redirect http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /chromebook", s.handleChromebookPage)
	mux.HandleFunc("GET /install/chromebook.zip", s.handleChromebookZip)
	mux.HandleFunc("GET /brand/", s.handleBrand) // public theme assets for the setup page
	mux.HandleFunc("POST /api/agent/register", s.handleAgentRegister)
	mux.HandleFunc("GET /api/agent/ws", s.handleAgentWS)
	mux.HandleFunc("GET /api/agent/transfers/{id}/content", s.handleAgentTransferContent)
	mux.Handle("/", redirect)
	return s.securityHeaders(s.csrfGuard(mux))
}

// chromebookURL is the setup page address for operators to hand out, or ""
// when there is no plain-HTTP listener.
func (i Info) chromebookURL() string {
	if i.PlainPort == 0 {
		return ""
	}
	for _, u := range i.URLs {
		host := hostOf(u)
		if host != "" && host != "localhost" {
			return "http://" + net.JoinHostPort(host, strconv.Itoa(i.PlainPort)) + "/chromebook"
		}
	}
	return ""
}

func hostOf(u string) string {
	for _, p := range []string{"https://", "http://"} {
		if len(u) > len(p) && u[:len(p)] == p {
			h, _, err := net.SplitHostPort(u[len(p):])
			if err != nil {
				return u[len(p):]
			}
			return h
		}
	}
	return ""
}
