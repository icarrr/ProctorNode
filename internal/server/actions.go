package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
)

// Per-device outcome of an operator action.
const (
	StatusOK          = "ok"
	StatusOffline     = "offline"
	StatusUnsupported = "unsupported"
	StatusNotApproved = "not_approved"
	StatusNotFound    = "not_found"
	StatusError       = "error"
	StatusQueued      = "queued" // stored; applies when the device connects or a user logs in
)

// actionDef maps an operator-facing action to the agent command, the
// capability it needs and the audit action it records.
type actionDef struct {
	command    string
	capability func(protocol.Capabilities) bool
	audit      string
}

var operatorActions = map[string]actionDef{
	"restart":  {protocol.ActionRestart, func(c protocol.Capabilities) bool { return c.Power }, audit.ActionRestartDevice},
	"shutdown": {protocol.ActionShutdown, func(c protocol.Capabilities) bool { return c.Power }, audit.ActionShutdownDevice},
}

const (
	commandTimeout   = 10 * time.Second
	bulkConcurrency  = 16
	maxActionTargets = 1000
)

type actionRequest struct {
	Action    string   `json:"action"`
	DeviceIDs []string `json:"device_ids"`
	RoomID    *int64   `json:"room_id"`
	Message   string   `json:"message"` // lock (optional) and notify (required)
}

// ActionResult is one device's outcome.
type ActionResult struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// handleAction runs an action on a list of devices or a whole room.
// It always answers 200 with per-device results; a device that cannot run
// the action is reported, not treated as a request failure.
func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	var req actionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	def, ok := operatorActions[req.Action]
	isLock := req.Action == "lock" || req.Action == "unlock"
	isAwake := req.Action == "keep_awake" || req.Action == "allow_sleep"
	isUpdate := req.Action == "update_agent"
	isNotify := req.Action == "notify"
	if !ok && !isLock && !isAwake && !isUpdate && !isNotify {
		writeError(w, http.StatusBadRequest, "unknown action "+req.Action)
		return
	}
	// Restart and shutdown stay open to proctors; replacing the agent does not.
	if isUpdate && userFrom(r.Context()).Role != auth.RoleAdmin {
		writeError(w, http.StatusForbidden, "admin only")
		return
	}
	if (len(req.DeviceIDs) == 0) == (req.RoomID == nil) {
		writeError(w, http.StatusBadRequest, "give either device_ids or room_id")
		return
	}
	if len(req.Message) > 500 {
		writeError(w, http.StatusBadRequest, "message too long")
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	if isNotify && req.Message == "" {
		writeError(w, http.StatusBadRequest, "message required")
		return
	}
	if len(req.DeviceIDs) > maxActionTargets {
		writeError(w, http.StatusBadRequest, "too many devices")
		return
	}

	targets, missing, err := s.resolveTargets(r.Context(), req.DeviceIDs, req.RoomID)
	if err != nil {
		s.storeError(w, err)
		return
	}
	user := userFrom(r.Context()).Username

	// Set once here: the closure below runs concurrently and must only read def.
	switch req.Action {
	case "lock":
		def.audit = audit.ActionLockDevice
	case "unlock":
		def.audit = audit.ActionUnlockDevice
	case "keep_awake":
		def.audit = audit.ActionKeepAwakeOn
	case "allow_sleep":
		def.audit = audit.ActionKeepAwakeOff
	case "update_agent":
		def.audit = audit.ActionUpdateAgent
	case "notify":
		def.audit = audit.ActionSendMessage
	}

	var mu sync.Mutex
	results := missing
	forEach(targets, bulkConcurrency, func(d device.Device) {
		var res ActionResult
		switch {
		case isLock:
			res = s.setLock(r.Context(), d, req.Action == "lock", req.Message)
		case isAwake:
			res = s.setKeepAwake(r.Context(), d, req.Action == "keep_awake")
		case isUpdate:
			res = s.updateAgent(r.Context(), d)
		case isNotify:
			res = s.sendNotify(r.Context(), d, req.Message)
		default:
			res = s.runOnDevice(r.Context(), d, def)
		}
		detail, result := res.Status, audit.ResultSuccess
		if res.Status == StatusQueued {
			detail = "queued"
			if res.Error != "" {
				detail += ": " + res.Error
			}
		} else if res.Status != StatusOK {
			result = audit.ResultFailure
			if res.Error != "" {
				detail += ": " + res.Error
			}
		} else {
			detail = ""
		}
		if isNotify {
			detail = strings.TrimSpace(req.Message + " " + detail)
		}
		s.Audit.Record(r.Context(), user, def.audit, d.Name, detail, result)
		mu.Lock()
		results = append(results, res)
		mu.Unlock()
	})
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	writeJSON(w, http.StatusOK, results)
}

// resolveTargets loads the devices an action applies to. Unknown ids come back
// as not_found results rather than an error.
func (s *Server) resolveTargets(ctx context.Context, ids []string, roomID *int64) ([]device.Device, []ActionResult, error) {
	missing := []ActionResult{}
	if roomID != nil {
		if _, err := s.Devices.GetRoom(ctx, *roomID); err != nil {
			return nil, nil, err
		}
		all, err := s.Devices.List(ctx)
		if err != nil {
			return nil, nil, err
		}
		var out []device.Device
		for _, d := range all {
			if d.RoomID != nil && *d.RoomID == *roomID {
				out = append(out, d)
			}
		}
		return out, missing, nil
	}
	seen := map[string]bool{}
	var out []device.Device
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		d, err := s.Devices.Get(ctx, id)
		if errors.Is(err, device.ErrNotFound) {
			missing = append(missing, ActionResult{DeviceID: id, Name: id, Status: StatusNotFound})
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		out = append(out, d)
	}
	return out, missing, nil
}

// checkDevice applies the rules shared by every action: approved, currently
// connected, reports the capability. Offline is checked before capability
// because a device that never connected has reported no capabilities yet.
func (s *Server) checkDevice(d device.Device, capable func(protocol.Capabilities) bool) string {
	switch {
	case !d.Approved:
		return StatusNotApproved
	case !s.Registry.IsOnline(d.ID):
		return StatusOffline
	case !capable(d.Capabilities):
		return StatusUnsupported
	}
	return ""
}

func (s *Server) runOnDevice(ctx context.Context, d device.Device, def actionDef) ActionResult {
	out := ActionResult{DeviceID: d.ID, Name: d.Name}
	if st := s.checkDevice(d, def.capability); st != "" {
		out.Status = st
		return out
	}
	res, err := s.agents.request(ctx, d.ID, def.command, nil, commandTimeout)
	return withResult(out, res, err)
}

// sendNotify shows a short message on a connected device's screen. It is live
// only: an offline device does not get it later.
func (s *Server) sendNotify(ctx context.Context, d device.Device, msg string) ActionResult {
	out := ActionResult{DeviceID: d.ID, Name: d.Name}
	if st := s.checkDevice(d, func(c protocol.Capabilities) bool { return c.Notify }); st != "" {
		out.Status = st
		if st == StatusUnsupported {
			out.Error = "agent too old or platform without messages"
		}
		return out
	}
	res, err := s.agents.request(ctx, d.ID, protocol.ActionNotify, protocol.NotifyParams{Text: lockText(d, msg)}, commandTimeout)
	out = withResult(out, res, err)
	if out.Status == StatusOK {
		var lr protocol.LockResult
		if json.Unmarshal(res.Data, &lr) == nil && !lr.Applied {
			out.Error = lr.Note // e.g. nobody logged in: nothing on screen
		}
	}
	return out
}

// setLock records the desired lock state and pushes it to the device if it
// is online. Offline devices (and devices with nobody logged in) get it later.
func (s *Server) setLock(ctx context.Context, d device.Device, locked bool, message string) ActionResult {
	out := ActionResult{DeviceID: d.ID, Name: d.Name}
	switch {
	case !d.Approved:
		out.Status = StatusNotApproved
		return out
	case d.LastSeen != nil && !d.Capabilities.Lock:
		out.Status = StatusUnsupported // known platform without lock support
		return out
	}
	if !locked {
		message = ""
	}
	if err := s.Devices.SetLock(ctx, d.ID, locked, message); err != nil {
		out.Status, out.Error = StatusError, err.Error()
		return out
	}
	defer s.pushDevice(d.ID)
	if !s.Registry.IsOnline(d.ID) {
		out.Status = StatusQueued
		return out
	}
	res, err := s.agents.request(ctx, d.ID, protocol.ActionLockSet, protocol.LockParams{Locked: locked, Message: lockText(d, message)}, commandTimeout)
	out = withResult(out, res, err)
	if out.Status == StatusOffline {
		out.Status = StatusQueued
	}
	if out.Status == StatusOK {
		var lr protocol.LockResult
		if json.Unmarshal(res.Data, &lr) == nil && !lr.Applied {
			out.Status, out.Error = StatusQueued, lr.Note
		}
	}
	return out
}

// setKeepAwake records the desired keep-awake state and pushes it if the
// device is online. Offline devices get it when they connect.
func (s *Server) setKeepAwake(ctx context.Context, d device.Device, on bool) ActionResult {
	out := ActionResult{DeviceID: d.ID, Name: d.Name}
	if !d.Approved {
		out.Status = StatusNotApproved
		return out
	}
	if err := s.Devices.SetKeepAwake(ctx, d.ID, on); err != nil {
		out.Status, out.Error = StatusError, err.Error()
		return out
	}
	defer s.pushDevice(d.ID)
	switch {
	case !s.Registry.IsOnline(d.ID):
		out.Status = StatusQueued
		return out
	case !d.Capabilities.KeepAwake:
		// Stored anyway: an agent updated later picks it up on connect.
		out.Status, out.Error = StatusUnsupported, "agent too old or platform without keep-awake"
		return out
	}
	res, err := s.agents.request(ctx, d.ID, protocol.ActionKeepAwake, protocol.KeepAwakeParams{On: on}, commandTimeout)
	out = withResult(out, res, err)
	if out.Status == StatusOffline {
		out.Status = StatusQueued
	}
	return out
}

// pushKeepAwake sends the stored keep-awake state to a device that just connected.
func (s *Server) pushKeepAwake(d device.Device, caps protocol.Capabilities) {
	if !d.Approved || !caps.KeepAwake {
		return
	}
	go func() {
		if _, err := s.agents.request(contextBG(), d.ID, protocol.ActionKeepAwake,
			protocol.KeepAwakeParams{On: d.KeepAwake}, commandTimeout); err != nil {
			s.Log.Debug("push keep-awake", "device", d.ID, "err", err)
		}
	}()
}

// pushLockState sends the stored desired state to a device that just connected.
func (s *Server) pushLockState(d device.Device, caps protocol.Capabilities) {
	if !d.Approved || !caps.Lock {
		return
	}
	go func() {
		_, err := s.agents.request(contextBG(), d.ID, protocol.ActionLockSet,
			protocol.LockParams{Locked: d.LockDesired, Message: lockText(d, d.LockMessage)}, commandTimeout)
		if err != nil {
			s.Log.Debug("push lock state", "device", d.ID, "err", err)
		}
	}()
}

// lockText puts the console's device name on the lock screen; agents render Message as-is,
// so this works without an agent update. The stored message stays unprefixed.
func lockText(d device.Device, msg string) string {
	if msg == "" {
		return d.Name
	}
	return d.Name + " — " + msg
}

// withResult converts a transport error or agent Result into an ActionResult.
func withResult(out ActionResult, res protocol.Result, err error) ActionResult {
	switch {
	case errors.Is(err, errNotConnected):
		out.Status = StatusOffline
	case err != nil:
		out.Status, out.Error = StatusError, err.Error()
	case res.OK:
		out.Status = StatusOK
	case res.Code == protocol.CodeUnsupported:
		out.Status, out.Error = StatusUnsupported, res.Error
	default:
		out.Status, out.Error = StatusError, res.Error
	}
	return out
}

// handleDeviceProcesses returns the device's running processes (PRD §15).
func (s *Server) handleDeviceProcesses(w http.ResponseWriter, r *http.Request) {
	d, err := s.Devices.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.storeError(w, err)
		return
	}
	if st := s.checkDevice(d, func(c protocol.Capabilities) bool { return c.Processes }); st != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "cannot list processes: " + st, "status": st})
		return
	}
	res, err := s.agents.request(r.Context(), d.ID, protocol.ActionProcesses, nil, 15*time.Second)
	if out := withResult(ActionResult{}, res, err); out.Status != StatusOK {
		msg := out.Status
		if out.Error != "" {
			msg += ": " + out.Error
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg, "status": out.Status})
		return
	}
	var procs []protocol.ProcessInfo
	if err := json.Unmarshal(res.Data, &procs); err != nil {
		writeError(w, http.StatusBadGateway, "agent returned an invalid process list")
		return
	}
	writeJSON(w, http.StatusOK, procs)
}
