package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"regexp"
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
	m  map[string][]byte // "zip|json <server>" → bundle
}

// chromebookFiles returns the extension's files, preconfigured for server
// (path → content, with config.json added).
func chromebookFiles(files fs.FS, server string) (map[string][]byte, error) {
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
	return contents, nil
}

// chromebookZip returns the extension, preconfigured for server, as a zip.
// The output is deterministic: sorted entries, fixed timestamps.
func chromebookZip(files fs.FS, server string) ([]byte, error) {
	contents, err := chromebookFiles(files, server)
	if err != nil {
		return nil, err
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

// extensionServerURL is the console URL the extension must use: public_url
// when asked through the tunnel, else plain HTTP as this request reached it.
func (s *Server) extensionServerURL(r *http.Request) (string, bool) {
	if s.isPublic(r) {
		return s.Info.PublicURL, true
	}
	if !validHost.MatchString(r.Host) {
		return "", false
	}
	return "http://" + r.Host, true
}

// toPlainListener redirects a Chromebook setup request that arrived over
// HTTPS to the plain-HTTP listener, whose address the extension must use.
// It reports whether it handled the request.
func (s *Server) toPlainListener(w http.ResponseWriter, r *http.Request) bool {
	if r.TLS == nil || s.isPublic(r) {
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
	target := "http://" + net.JoinHostPort(host, strconv.Itoa(s.Info.PlainPort)) + r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery // keeps ?update= for the Chromebook update page
	}
	http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	return true
}

func (s *Server) handleChromebookZip(w http.ResponseWriter, r *http.Request) {
	b, ok := s.chromebookBundle(w, r, "zip", chromebookZip)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="proctornode-chromebook.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// chromebookUpdate is what the extension's update page writes into its own
// folder: every file (base64 in JSON) plus the version it carries.
type chromebookUpdate struct {
	Version string            `json:"version"`
	Files   map[string][]byte `json:"files"`
}

// handleChromebookJSON serves the extension as one JSON document for the
// one-click update page (update.html), which writes the files itself.
func (s *Server) handleChromebookJSON(w http.ResponseWriter, r *http.Request) {
	b, ok := s.chromebookBundle(w, r, "json", func(files fs.FS, server string) ([]byte, error) {
		contents, err := chromebookFiles(files, server)
		if err != nil {
			return nil, err
		}
		return json.Marshal(chromebookUpdate{Version: s.extensionVersion(), Files: contents})
	})
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// chromebookBundle builds (and caches per server address) the extension in
// one format, after the checks every Chromebook download shares.
func (s *Server) chromebookBundle(w http.ResponseWriter, r *http.Request, kind string,
	build func(fs.FS, string) ([]byte, error)) ([]byte, bool) {
	if s.toPlainListener(w, r) {
		return nil, false
	}
	if s.ExtensionFS == nil {
		http.Error(w, "this console has no Chromebook agent built in\n", http.StatusNotFound)
		return nil, false
	}
	server, ok := s.extensionServerURL(r)
	if !ok {
		http.Error(w, "invalid Host header\n", http.StatusBadRequest)
		return nil, false
	}
	key := kind + " " + server
	s.zips.mu.Lock()
	b, cached := s.zips.m[key]
	s.zips.mu.Unlock()
	if !cached {
		var err error
		if b, err = build(s.ExtensionFS, server); err != nil {
			s.Log.Error("build chromebook "+kind, "err", err)
			http.Error(w, "internal error\n", http.StatusInternalServerError)
			return nil, false
		}
		s.zips.mu.Lock()
		if len(s.zips.m) > 32 { // many Host spellings: don't grow forever
			s.zips.m = map[string][]byte{}
		}
		s.zips.m[key] = b
		s.zips.mu.Unlock()
	}
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionInstallScript, "chromebook "+kind, "ip="+s.clientIP(r), "")
	return b, true
}

var validVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}$`)

var chromebookPage = template.Must(template.New("chromebook").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ProctorNode – Browser agent setup</title>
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
  {{if .Update}}
  <div class="card">
    <h1>Update the ProctorNode agent</h1>
    <p class="lead">Your teacher started an update to version <strong>{{.Update}}</strong> from <strong>{{.Server}}</strong>.
      Replace the files, and the agent restarts by itself. <strong>Don't remove the extension</strong>: that would
      need a new approval.</p>
    <ol>
      <li><a class="btn" href="/install/chromebook.zip" download>Download update</a></li>
      <li>Extract <code>proctornode-chromebook.zip</code>: on a Chromebook, right-click it in the <strong>Files</strong> app and choose <strong>Extract all</strong>; on Windows, macOS or Linux, open it from Downloads and extract it.</li>
      <li>Open the new <code>{{.Folder}}</code> folder, select everything (<kbd>Ctrl</kbd>+<kbd>A</kbd>) and copy it (<kbd>Ctrl</kbd>+<kbd>C</kbd>).</li>
      <li>Open the <code>{{.Folder}}</code> folder the agent was first installed from, paste (<kbd>Ctrl</kbd>+<kbd>V</kbd>) and choose <strong>Replace</strong>.
        Not sure which folder? <code>chrome://extensions</code> shows it under ProctorNode Agent → <em>Loaded from</em>.</li>
      <li>Done. Within a minute the agent restarts on the new version and this page closes.</li>
    </ol>
    <p class="note">If the page stays open: open <code>chrome://extensions</code> (Edge: <code>edge://extensions</code>) and click <strong>Update</strong> at the top (Developer mode).</p>
  </div>
  {{else}}
  <div class="card">
    <h1>Set up this computer</h1>
    <p class="lead">Installs the ProctorNode agent into this browser (Chromebook, or Chrome / Edge on Windows, macOS or Linux) for the console at <strong>{{.Server}}</strong>.</p>
    <ol>
      <li><a class="btn" href="/install/chromebook.zip" download>Download agent</a></li>
      <li>Extract <code>proctornode-chromebook.zip</code>: on a Chromebook, right-click it in the <strong>Files</strong> app and choose <strong>Extract all</strong>; on Windows, macOS or Linux, open it from Downloads and extract it somewhere it can stay (e.g. Documents).</li>
      <li>Open <code>chrome://extensions</code> (Edge: <code>edge://extensions</code>) in a new tab (copy it into the address bar) and turn on <strong>Developer mode</strong>.</li>
      <li>Click <strong>Load unpacked</strong> and choose the extracted <code>{{.Folder}}</code> folder.</li>
      <li>Done. Ask your teacher to approve this computer in the console.</li>
    </ol>
    <p class="note">Keep the extracted folder: the browser runs the agent from it. If Developer mode is greyed out, the device is managed by your school; ask the administrator to install ProctorNode through Google Admin or browser policy instead.</p>
    <p class="note">On Windows, macOS and Linux the agent sees only this browser: other browsers and apps aren't watched or blocked.</p>
  </div>
  {{end}}
</main>
</body>
</html>
`))

func (s *Server) handleChromebookPage(w http.ResponseWriter, r *http.Request) {
	if s.toPlainListener(w, r) {
		return
	}
	server, ok := s.extensionServerURL(r)
	if !ok {
		http.Error(w, "invalid Host header\n", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	// ?update=<version> is the page the extension opens for "Update agent".
	update := r.URL.Query().Get("update")
	if !validVersion.MatchString(update) {
		update = ""
	}
	chromebookPage.Execute(w, map[string]string{"Server": server, "Folder": chromebookZipFolder, "Update": update})
}

// PlainHandler is the handler for the plain-HTTP listener (:8080) next to the
// HTTPS console. It serves only what an unmanaged Chromebook needs (the setup
// page and its public /brand/ assets, the preconfigured extension and the
// agent endpoints) and hands
// everything else to redirect, so the operator UI and API stay HTTPS-only.
func (s *Server) PlainHandler(redirect http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /chromebook", s.handleChromebookPage)
	mux.HandleFunc("GET /browser", s.handleChromebookPage) // same page; the agent runs in any Chrome/Edge
	mux.HandleFunc("GET /chrome", s.handleChromebookPage)
	mux.HandleFunc("GET /install/chromebook.zip", s.handleChromebookZip)
	mux.HandleFunc("GET /install/chromebook.json", s.handleChromebookJSON)
	mux.HandleFunc("GET /brand/", s.handleBrand) // public theme assets for the setup page
	mux.HandleFunc("POST /api/agent/register", s.handleAgentRegister)
	mux.HandleFunc("GET /api/agent/ws", s.handleAgentWS)
	mux.HandleFunc("GET /api/agent/transfers/{id}/content", s.handleAgentTransferContent)
	mux.HandleFunc("GET /api/agent/identity", s.handleAgentIdentity)
	// Windows 7 setup (BuildWindows7Command): only the windows7 agents, whose
	// SHA-256 the setup line checks, since this listener has no TLS.
	mux.HandleFunc("GET /install/agent/{platform}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.PathValue("platform"), "windows7-") {
			http.NotFound(w, r)
			return
		}
		s.handleInstallAgent(w, r)
	})
	mux.Handle("/", redirect)
	return s.securityHeaders(s.csrfGuard(mux))
}

// handleAgentIdentity lets a browser agent that lost the console (new IP)
// recognise it while scanning the subnet. Nothing secret: the UDP beacon
// broadcasts the same fingerprint. CORS is open so any address can be probed.
func (s *Server) handleAgentIdentity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, map[string]string{"service": "proctornode-console", "fingerprint": s.Info.Fingerprint})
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
