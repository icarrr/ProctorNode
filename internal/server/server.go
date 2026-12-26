// Package server exposes the console's HTTP API, the agent and browser
// WebSocket endpoints, and the embedded operator UI on one port (PRD §26).
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/filetransfer"
)

// Version is reported by /api/server-info; set from main via ldflags.
var Version = "dev"

const sessionCookie = "pn_session"

// Server wires the console's components to HTTP.
type Server struct {
	Auth     *auth.Service
	Audit    *audit.Log
	Devices  *device.Store
	Registry *device.Registry
	Files    *filetransfer.Store
	Exams    *exam.Store
	WebFS    fs.FS // built UI; nil disables static serving
	// AgentsDir holds agent binaries (proctornode-agent-<os>-<arch>[.exe]) served
	// to the one-line setup scripts. Empty disables binary downloads.
	AgentsDir string
	// ExtensionFS is the ChromeOS agent extension, served preconfigured at
	// /install/chromebook.zip. Nil disables Chromebook setup.
	ExtensionFS fs.FS
	Info        Info // shown in the UI so operators can verify agents' pinned cert
	// LiveURLs lists the console's addresses right now, since its IP can change
	// (DHCP) while it runs. Nil keeps Info.URLs.
	LiveURLs func() []string
	Log      *slog.Logger
	// OnCredentialsChanged (optional) runs after any operator password change,
	// reset or rename (the console drops its first-run password file then).
	OnCredentialsChanged func()

	agents   *agentHub
	browsers *browserHub
	screens  *screenState
	policies *policyAcks
	throttle *auth.Throttle
	// registerLimit caps agent registrations per IP (enrollment is open).
	registerLimit *auth.Throttle
	hashes        *agentHashes
	zips          *zipCache
	extVersion    *extVersionCache
}

// extVersionCache holds the built-in Chromebook extension's version, read
// once from ExtensionFS.
type extVersionCache struct {
	once sync.Once
	v    string
}

// Info is public metadata about this console.
type Info struct {
	Version     string   `json:"version"`
	Fingerprint string   `json:"fingerprint"` // SHA-256 of the TLS cert, "" when plain HTTP
	SPKIPin     string   `json:"spki_pin"`    // base64 SHA-256 of the cert's public key (curl --pinnedpubkey)
	URLs        []string `json:"urls"`
	// PublicURL is the console's Cloudflare Tunnel address ("" = none).
	PublicURL string `json:"-"`
	// AgentPlatforms lists agent builds available for one-line setup; filled per request.
	AgentPlatforms []string `json:"agent_platforms"`
	// PlainPort is the plain-HTTP listener serving Chromebook setup (0 = none).
	PlainPort int `json:"-"`
	// LocalURL is the loopback plain-HTTP UI address for the desktop app ("" = none).
	LocalURL string `json:"-"`
	// Setup holds the one-line install commands for clients; filled per request.
	Setup *SetupCommands `json:"setup,omitempty"`
}

// info returns Info with the console's current addresses.
func (s *Server) info() Info {
	i := s.Info
	if s.LiveURLs != nil {
		i.URLs = s.LiveURLs()
	}
	return i
}

// New builds a Server and hooks registry changes to browser pushes.
func New(s Server) *Server {
	srv := &s
	if srv.Log == nil {
		srv.Log = slog.Default()
	}
	srv.agents = newAgentHub()
	srv.browsers = newBrowserHub(srv.Log)
	srv.screens = newScreenState()
	srv.policies = &policyAcks{}
	srv.throttle = auth.NewThrottle()
	// 60: a whole lab behind one NAT shares an address.
	srv.registerLimit = &auth.Throttle{Max: 60, Window: 5 * time.Minute, Lockout: 5 * time.Minute, Now: time.Now}
	srv.hashes = &agentHashes{m: map[string]hashEntry{}}
	srv.zips = &zipCache{m: map[string][]byte{}}
	srv.extVersion = &extVersionCache{}
	srv.Registry.OnChange = srv.pushDevice
	return srv
}

// Run starts background loops (offline sweep) until ctx ends.
func (s *Server) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Registry.Sweep()
			s.sweepRemote()
		}
	}
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Public.
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", s.handleLogout)
	mux.HandleFunc("POST /api/agent/register", s.handleAgentRegister)
	mux.HandleFunc("GET /api/agent/ws", s.handleAgentWS)
	mux.HandleFunc("GET /api/agent/transfers/{id}/content", s.handleAgentTransferContent)
	mux.HandleFunc("GET /api/agent/identity", s.handleAgentIdentity)
	mux.HandleFunc("GET /install/{file}", s.handleInstallScript) // linux.sh, windows.ps1
	mux.HandleFunc("GET /install/chromebook.zip", s.handleChromebookZip)
	mux.HandleFunc("GET /install/chromebook.json", s.handleChromebookJSON)
	mux.HandleFunc("GET /chromebook", s.handleChromebookPage)
	mux.HandleFunc("GET /browser", s.handleChromebookPage)
	mux.HandleFunc("GET /chrome", s.handleChromebookPage)
	mux.HandleFunc("GET /{$}", s.handleLanding) // landing page, or the UI when signed in
	mux.HandleFunc("GET /brand/", s.handleBrand)
	mux.HandleFunc("GET /install/agent/{platform}", s.handleInstallAgent)

	// Operator.
	op := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireUser(h)) }
	// adm routes change accounts, enrolment, rooms or stored files: admins only.
	adm := func(pattern string, h http.HandlerFunc) { op(pattern, requireAdmin(h)) }
	op("GET /api/me", s.handleMe)
	op("GET /api/server-info", s.handleServerInfo)
	op("GET /api/stop-code", s.handleGetStopCode)
	op("PUT /api/stop-code", s.handleSetStopCode)
	op("POST /api/me/password", s.handleChangePassword)
	adm("GET /api/users", s.handleListUsers)
	adm("POST /api/users", s.handleCreateUser)
	adm("DELETE /api/users/{id}", s.handleDeleteUser)
	adm("PATCH /api/users/{id}", s.handleRenameUser)
	adm("POST /api/users/{id}/password", s.handleResetPassword)
	op("GET /api/ws", s.handleBrowserWS)
	op("GET /api/screen/ws", s.handleScreenWS)

	op("GET /api/devices", s.handleListDevices)
	op("GET /api/devices/{id}", s.handleGetDevice)
	adm("PATCH /api/devices/{id}", s.handleUpdateDevice)
	adm("POST /api/devices/{id}/approve", s.handleApproveDevice)
	adm("DELETE /api/devices/{id}", s.handleDeleteDevice)
	adm("POST /api/devices/{id}/block", s.handleBlockDevice)
	adm("GET /api/blocked-machines", s.handleListBlocked)
	adm("DELETE /api/blocked-machines/{machine_id}", s.handleUnblock)
	op("GET /api/devices/{id}/processes", s.handleDeviceProcesses)
	op("POST /api/actions", s.handleAction)

	op("GET /api/rooms", s.handleListRooms)
	adm("POST /api/rooms", s.handleCreateRoom)
	adm("PATCH /api/rooms/{id}", s.handleRenameRoom)
	adm("DELETE /api/rooms/{id}", s.handleDeleteRoom)

	op("GET /api/audit", s.handleListAudit)

	op("GET /api/files", s.handleListFiles)
	op("POST /api/files", s.handleUploadFile)
	adm("DELETE /api/files/{id}", s.handleDeleteFile)
	op("GET /api/exams", s.handleListExams)
	op("GET /api/exams/defaults", s.handleExamDefaults)
	op("POST /api/exams", s.handleCreateExam)
	op("GET /api/exams/{id}", s.handleGetExam)
	op("PATCH /api/exams/{id}", s.handleUpdateExam)
	op("POST /api/exams/{id}/allow", s.handleAllowFromAlert)
	op("POST /api/exams/{id}/revoke", s.handleRevokeFromAlert)
	adm("DELETE /api/exams/{id}", s.handleDeleteExam)
	op("POST /api/exams/{id}/transition", s.handleExamTransition)
	op("GET /api/exams/{id}/readiness", s.handleExamReadiness)
	op("GET /api/exams/{id}/alerts", s.handleExamAlerts)
	op("GET /api/exams/{id}/report.csv", s.handleExamReport)
	op("GET /api/alerts/open", s.handleOpenAlerts)
	op("POST /api/alerts/{id}/ack", s.handleAckAlert)

	op("GET /api/transfers", s.handleListTransfers)
	op("POST /api/transfers", s.handleCreateTransfer)
	op("POST /api/transfers/{id}/retry", s.handleRetryTransfer)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	if s.WebFS != nil {
		mux.Handle("/", staticHandler(s.WebFS))
	}
	return s.securityHeaders(s.csrfGuard(mux))
}

// Middleware ------------------------------------------------------------------

type ctxKey int

const userKey ctxKey = 1

func userFrom(ctx context.Context) auth.User {
	u, _ := ctx.Value(userKey).(auth.User)
	return u
}

func (s *Server) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "login required")
			return
		}
		u, err := s.Auth.SessionUser(r.Context(), c.Value)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "login required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	})
}

// requireAdmin runs inside requireUser and turns proctors away.
func requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if userFrom(r.Context()).Role != auth.RoleAdmin {
			writeError(w, http.StatusForbidden, "admin only")
			return
		}
		next(w, r)
	}
}

// csrfGuard blocks cross-site state changes. The session cookie is
// SameSite=Strict; on top of that, mutating requests must not come from a
// foreign Origin and must carry a JSON or octet-stream body (HTML forms can
// send neither, and cross-site fetch with them needs a CORS preflight).
func (s *Server) csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		// Agents authenticate with a device token, never a cookie, so CSRF does
		// not apply; the Chromebook extension posts from chrome-extension://.
		if o := r.Header.Get("Origin"); o != "" && !strings.HasPrefix(r.URL.Path, "/api/agent/") {
			u, err := url.Parse(o)
			if err != nil || u.Host != r.Host {
				writeError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
		}
		ct := r.Header.Get("Content-Type")
		if r.ContentLength != 0 && !strings.HasPrefix(ct, "application/json") && !strings.HasPrefix(ct, "application/octet-stream") {
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// Helpers ---------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// decodeJSON reads a size-limited JSON body into v.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// storeError maps repository errors to HTTP responses.
func (s *Server) storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, device.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, device.ErrNameRequired), errors.Is(err, device.ErrBadStopCode):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, device.ErrNameTaken):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.Log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// isPublic reports whether the request was made to the public_url host.
func (s *Server) isPublic(r *http.Request) bool {
	return s.Info.PublicURL != "" && strings.EqualFold("https://"+r.Host, s.Info.PublicURL)
}

// clientIP is the peer address. Tunnel requests all come from cloudflared on
// this machine, so for those it is the address Cloudflare reports. Any other
// peer could forge the header.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if s.isPublic(r) && net.ParseIP(host).IsLoopback() {
		if ip := net.ParseIP(r.Header.Get("CF-Connecting-IP")); ip != nil {
			return ip.String()
		}
	}
	return host
}
