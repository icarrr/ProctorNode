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
	Info      Info // shown in the UI so operators can verify agents' pinned cert
	Log       *slog.Logger
	// OnPasswordChanged (optional) runs after an operator changes their own password.
	OnPasswordChanged func(username string)

	agents   *agentHub
	browsers *browserHub
	screens  *screenState
	policies *policyAcks
	throttle *auth.Throttle
	hashes   *agentHashes
}

// Info is public metadata about this console.
type Info struct {
	Version     string   `json:"version"`
	Fingerprint string   `json:"fingerprint"` // SHA-256 of the TLS cert, "" when plain HTTP
	SPKIPin     string   `json:"spki_pin"`    // base64 SHA-256 of the cert's public key (curl --pinnedpubkey)
	URLs        []string `json:"urls"`
	// AgentPlatforms lists agent builds available for one-line setup; filled per request.
	AgentPlatforms []string `json:"agent_platforms"`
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
	srv.hashes = &agentHashes{m: map[string]hashEntry{}}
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
	mux.HandleFunc("GET /install/{file}", s.handleInstallScript)
	mux.HandleFunc("GET /install/agent/{platform}", s.handleInstallAgent)

	// Operator.
	op := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireUser(h)) }
	op("GET /api/me", s.handleMe)
	op("GET /api/server-info", s.handleServerInfo)
	op("POST /api/me/password", s.handleChangePassword)
	op("GET /api/users", s.handleListUsers)
	op("POST /api/users", s.handleCreateUser)
	op("DELETE /api/users/{id}", s.handleDeleteUser)
	op("GET /api/ws", s.handleBrowserWS)
	op("GET /api/screen/ws", s.handleScreenWS)

	op("GET /api/devices", s.handleListDevices)
	op("GET /api/devices/{id}", s.handleGetDevice)
	op("PATCH /api/devices/{id}", s.handleUpdateDevice)
	op("POST /api/devices/{id}/approve", s.handleApproveDevice)
	op("DELETE /api/devices/{id}", s.handleDeleteDevice)
	op("GET /api/devices/{id}/processes", s.handleDeviceProcesses)
	op("POST /api/actions", s.handleAction)

	op("GET /api/rooms", s.handleListRooms)
	op("POST /api/rooms", s.handleCreateRoom)
	op("PATCH /api/rooms/{id}", s.handleRenameRoom)
	op("DELETE /api/rooms/{id}", s.handleDeleteRoom)

	op("GET /api/audit", s.handleListAudit)

	op("GET /api/files", s.handleListFiles)
	op("POST /api/files", s.handleUploadFile)
	op("DELETE /api/files/{id}", s.handleDeleteFile)
	op("GET /api/exams", s.handleListExams)
	op("GET /api/exams/defaults", s.handleExamDefaults)
	op("POST /api/exams", s.handleCreateExam)
	op("GET /api/exams/{id}", s.handleGetExam)
	op("PATCH /api/exams/{id}", s.handleUpdateExam)
	op("DELETE /api/exams/{id}", s.handleDeleteExam)
	op("POST /api/exams/{id}/transition", s.handleExamTransition)
	op("GET /api/exams/{id}/readiness", s.handleExamReadiness)
	op("GET /api/exams/{id}/alerts", s.handleExamAlerts)
	op("POST /api/alerts/{id}/ack", s.handleAckAlert)

	op("GET /api/transfers", s.handleListTransfers)
	op("POST /api/transfers", s.handleCreateTransfer)
	op("POST /api/transfers/{id}/retry", s.handleRetryTransfer)

	op("GET /api/enrollment-tokens", s.handleListEnrollTokens)
	op("POST /api/enrollment-tokens", s.handleCreateEnrollToken)
	op("DELETE /api/enrollment-tokens/{id}", s.handleRevokeEnrollToken)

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
		if o := r.Header.Get("Origin"); o != "" {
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
	case errors.Is(err, device.ErrNameRequired):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, device.ErrNameTaken):
		writeError(w, http.StatusConflict, err.Error())
	default:
		s.Log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
