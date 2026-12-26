package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
)

// HeartbeatInterval is what the console tells agents to use.
const HeartbeatInterval = 5 * time.Second

func contextBG() context.Context { return context.Background() }

// agentHub holds the live WebSocket of each connected agent and the
// commands waiting for their results.
type agentHub struct {
	mu      sync.Mutex
	conns   map[string]*websocket.Conn
	pending map[string]pendingRequest // request id → waiter
	seq     uint64
}

func newAgentHub() *agentHub {
	return &agentHub{conns: map[string]*websocket.Conn{}, pending: map[string]pendingRequest{}}
}

// add registers c for id, closing any previous connection for the same device.
func (h *agentHub) add(id string, c *websocket.Conn) {
	h.mu.Lock()
	old := h.conns[id]
	h.conns[id] = c
	h.mu.Unlock()
	if old != nil {
		// Not inline: the old connection is usually dead, and Close waits up to 10 s
		// for its answer while the device would still show as offline.
		go old.Close(websocket.StatusPolicyViolation, "replaced by a newer connection")
	}
}

// remove unregisters c; returns false if a newer connection already replaced
// it. Commands still waiting on this device fail immediately.
func (h *agentHub) remove(id string, c *websocket.Conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[id] != c {
		return false
	}
	delete(h.conns, id)
	h.failPendingLocked(id, "agent disconnected")
	return true
}

func (h *agentHub) get(id string) *websocket.Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id]
}

func (h *agentHub) disconnect(id, reason string) {
	if c := h.get(id); c != nil {
		c.Close(websocket.StatusPolicyViolation, reason)
	}
}

func (h *agentHub) send(ctx context.Context, id, typ string, v any) error {
	c := h.get(id)
	if c == nil {
		return errors.New("agent not connected")
	}
	b, err := protocol.Encode(typ, "", v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageText, b)
}

func (s *Server) sendWelcome(ctx context.Context, d device.Device) {
	w := protocol.Welcome{
		DeviceName:        d.Name,
		Approved:          d.Approved,
		HeartbeatInterval: int(HeartbeatInterval.Seconds()),
		ScreenAck:         d.AgentType == "native",
	}
	// The code is the same on every device and its hash can be cracked offline, so
	// not to pending machines (anyone can register) or browser agents (a student
	// can inspect them, and they have no stop command).
	if d.Approved && d.AgentType == "native" {
		code, err := s.Devices.StopCode(ctx)
		if err != nil {
			s.Log.Error("load stop code", "err", err) // the agent keeps the hash it has
		} else {
			w.StopHash = auth.HashToken(code)
		}
	}
	s.agents.send(ctx, d.ID, protocol.TypeWelcome, w)
}

// Registration ----------------------------------------------------------------

// registerRequest is what an agent sends to enroll. Enrollment is open: there
// is no token. A new device is pending until an operator approves it. Old
// agents still send "enrollment_token"; it is ignored.
type registerRequest struct {
	MachineID string `json:"machine_id"`
	Hostname  string `json:"hostname"`
	OS        string `json:"os"`
	OSVersion string `json:"os_version"`
	Arch      string `json:"arch"`
	AgentType string `json:"agent_type"`
}

type registerResponse struct {
	DeviceID    string `json:"device_id"`
	DeviceToken string `json:"device_token"`
}

func (s *Server) handleAgentRegister(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	// Every attempt counts toward the per-IP limit, not just failures:
	// the endpoint is open, so this is what keeps one host from flooding it.
	if ok, wait := s.registerLimit.Allowed(ip); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too many registrations from this address; try again later")
		return
	}
	s.registerLimit.Fail(ip)

	var req registerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	id, token, err := s.Devices.Register(r.Context(), device.Registration{
		MachineID: req.MachineID, Hostname: req.Hostname, OS: req.OS, OSVersion: req.OSVersion,
		Arch: req.Arch, AgentType: req.AgentType, IP: ip,
	})
	switch {
	case errors.Is(err, device.ErrBlocked):
		s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionDeviceRegistered, req.Hostname,
			"blocked machine, ip="+ip, audit.ResultFailure)
		writeError(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, device.ErrTooManyPending):
		s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionDeviceRegistered, req.Hostname,
			"pending queue full, ip="+ip, audit.ResultFailure)
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.agents.disconnect(id, "re-registered") // old credentials are now void
	s.Audit.Record(r.Context(), audit.ActorSystem, audit.ActionDeviceRegistered, req.Hostname,
		"ip="+ip+" os="+req.OS, "")
	s.pushDevice(id)
	writeJSON(w, http.StatusOK, registerResponse{DeviceID: id, DeviceToken: token})
}

// WebSocket -------------------------------------------------------------------

// handleAgentWS authenticates "Authorization: Bearer <device_id>:<token>",
// expects a Hello, then reads heartbeats until the connection drops.
func (s *Server) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	d, ok := s.agentFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, auth.ErrInvalidToken.Error())
		return
	}

	// Agents authenticate with a device token, so the Origin check (meant
	// for cookie-authenticated browsers) does not apply; the ChromeOS agent
	// connects from a chrome-extension:// origin. Browser clients require the
	// server to echo a subprotocol they offered, hence "proctornode".
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"proctornode"}})
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	defer c.CloseNow()
	ctx := r.Context()
	log := s.Log.With("device", d.ID, "name", d.Name)

	// Hello must arrive promptly.
	helloCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, msg, err := c.Read(helloCtx)
	cancel()
	if err != nil {
		return
	}
	env, err := protocol.Decode(msg)
	var hello protocol.Hello
	if err == nil && env.Type == protocol.TypeHello {
		err = env.DecodePayload(&hello)
	} else if err == nil {
		err = errors.New("expected hello, got " + env.Type)
	}
	if err != nil {
		log.Warn("bad hello", "err", err)
		c.Close(websocket.StatusProtocolError, "expected hello")
		return
	}
	if err := s.Devices.UpdateFromHello(ctx, d.ID, hello, s.clientIP(r)); err != nil {
		log.Error("store hello", "err", err)
	}

	s.agents.add(d.ID, c)
	s.Registry.Connected(d.ID)
	s.sendWelcome(ctx, d)
	log.Info("agent connected", "ip", s.clientIP(r), "version", hello.AgentVersion)
	if d.Approved {
		s.resendPending(d.ID)
		s.pushLockState(d, hello.Capabilities)
		s.pushKeepAwake(d, hello.Capabilities)
		s.onAgentScreenConnect(d.ID)
		s.pushExamPolicy(d)
	}

	var screenBytes, acked int64
	var readErr error // why the connection ended
	defer func() {
		if s.agents.remove(d.ID, c) {
			s.Registry.Disconnected(d.ID)
			s.onAgentScreenDisconnect(d.ID)
			s.Devices.TouchLastSeen(contextBG(), d.ID, time.Now())
			log.Info("agent disconnected", "err", readErr)
		}
	}()

	for {
		// A read that outlives 3 heartbeats means the agent is gone.
		readCtx, cancel := context.WithTimeout(ctx, 3*HeartbeatInterval+2*time.Second)
		typ, msg, err := c.Read(readCtx)
		cancel()
		if err != nil {
			readErr = err
			return
		}
		if typ == websocket.MessageBinary {
			s.Registry.Touch(d.ID)
			s.onScreenFrame(d.ID, msg)
			screenBytes += int64(len(msg))
			if d.AgentType == "native" && screenBytes-acked >= protocol.ScreenAckEvery {
				acked = screenBytes
				if b, err := protocol.Encode(protocol.TypeScreenAck, "", protocol.ScreenAck{Bytes: acked}); err == nil {
					wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					c.Write(wctx, websocket.MessageText, b) // if this fails, so does the next read
					cancel()
				}
			}
			continue
		}
		env, err := protocol.Decode(msg)
		if err != nil {
			log.Warn("bad message", "err", err)
			continue
		}
		switch env.Type {
		case protocol.TypeHeartbeat:
			var t protocol.Telemetry
			if err := env.DecodePayload(&t); err == nil {
				s.Registry.Heartbeat(d.ID, t)
			}
		case protocol.TypeResult:
			var res protocol.Result
			if err := env.DecodePayload(&res); err != nil {
				res = protocol.Result{Code: protocol.CodeError, Error: "malformed result"}
			}
			s.agents.resolve(d.ID, env.ID, res)
		case protocol.TypeEvent:
			s.handleAgentEvent(d.ID, env, log)
		default:
			log.Debug("unhandled agent message", "type", env.Type)
		}
	}
}

// handleAgentEvent dispatches an unsolicited agent event.
func (s *Server) handleAgentEvent(deviceID string, env protocol.Envelope, log *slog.Logger) {
	var ev protocol.Event
	if err := env.DecodePayload(&ev); err != nil {
		log.Warn("bad event", "err", err)
		return
	}
	switch ev.Kind {
	case protocol.EventScreenInfo:
		var info protocol.ScreenInfo
		if json.Unmarshal(ev.Data, &info) == nil {
			s.onScreenInfo(deviceID, info)
		}
	case protocol.EventPolicyViolation:
		var v protocol.Violation
		if json.Unmarshal(ev.Data, &v) == nil {
			s.handlePolicyViolation(deviceID, v)
		}
	case protocol.EventFileProgress:
		var p protocol.FileProgress
		if json.Unmarshal(ev.Data, &p) == nil {
			s.handleFileProgress(deviceID, p)
		}
	case protocol.EventUpdateFailed:
		s.onUpdateFailed(deviceID, ev.Data, log)
	default:
		log.Debug("unhandled agent event", "kind", ev.Kind)
	}
}
