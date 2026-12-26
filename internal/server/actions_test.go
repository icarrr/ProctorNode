package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
)

// fakeAgent is a registered, connected agent whose command replies are
// produced by reply (nil = never answer).
type fakeAgent struct {
	id     string
	token  string
	conn   *websocket.Conn
	cmds   chan protocol.Command
	inputs chan protocol.InputEvent
}

// next returns the first received command matching match.
func (fa *fakeAgent) next(t *testing.T, match func(protocol.Command) bool) protocol.Command {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case c := <-fa.cmds:
			if match(c) {
				return c
			}
		case <-timeout:
			t.Fatal("timed out waiting for command")
		}
	}
}

// all waits until every matcher has matched some command, in any order
// (concurrent pushes, e.g. lock and policy on connect, arrive unordered).
func (fa *fakeAgent) all(t *testing.T, matchers ...func(protocol.Command) bool) {
	t.Helper()
	pending := append([]func(protocol.Command) bool(nil), matchers...)
	timeout := time.After(5 * time.Second)
	for len(pending) > 0 {
		select {
		case c := <-fa.cmds:
			for i, m := range pending {
				if m(c) {
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
		case <-timeout:
			t.Fatalf("timed out: %d expected command(s) not received", len(pending))
		}
	}
}

// none fails if any already-received command has the given action.
func (fa *fakeAgent) none(t *testing.T, action string) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	for {
		select {
		case c := <-fa.cmds:
			if c.Action == action {
				t.Errorf("%s unexpectedly received %s", fa.id, action)
			}
		default:
			return
		}
	}
}

func isAction(a string) func(protocol.Command) bool {
	return func(c protocol.Command) bool { return c.Action == a }
}

// send writes an envelope from the fake agent.
func (fa *fakeAgent) send(t *testing.T, typ string, v any) {
	t.Helper()
	b, _ := protocol.Encode(typ, "", v)
	if err := fa.conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) connectAgent(t *testing.T, machineID string, caps protocol.Capabilities, approve bool, reply func(protocol.Command) *protocol.Result) *fakeAgent {
	t.Helper()
	return h.connectAgentHello(t, machineID, protocol.Hello{Hostname: machineID, Capabilities: caps}, approve, reply)
}

// connectAgentHello is connectAgent with a full Hello (OS, arch, binary hash…).
func (h *harness) connectAgentHello(t *testing.T, machineID string, hello protocol.Hello, approve bool, reply func(protocol.Command) *protocol.Result) *fakeAgent {
	t.Helper()
	ctx := context.Background()
	id, devToken, err := h.srv.Devices.Register(ctx, device.Registration{MachineID: machineID, Hostname: machineID, AgentType: "native"})
	if err != nil {
		t.Fatal(err)
	}
	if approve {
		// Keep the name and room of a device that registers again (Register keeps them too).
		d, _ := h.srv.Devices.Get(ctx, id)
		if _, err := h.srv.Devices.Update(ctx, id, d.Name, d.RoomID, true); err != nil {
			t.Fatal(err)
		}
	}
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/agent/ws"
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + id + ":" + devToken}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	b, _ := protocol.Encode(protocol.TypeHello, "", hello)
	c.Write(ctx, websocket.MessageText, b)

	fa := &fakeAgent{id: id, token: devToken, conn: c, cmds: make(chan protocol.Command, 64), inputs: make(chan protocol.InputEvent, 64)}
	go func() {
		for {
			_, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			env, _ := protocol.Decode(msg)
			if env.Type == protocol.TypeInput {
				var ev protocol.InputEvent
				env.DecodePayload(&ev)
				fa.inputs <- ev
				continue
			}
			if env.Type != protocol.TypeCommand {
				continue
			}
			var cmd protocol.Command
			env.DecodePayload(&cmd)
			fa.cmds <- cmd
			if reply == nil {
				continue
			}
			if res := reply(cmd); res != nil {
				b, _ := protocol.Encode(protocol.TypeResult, env.ID, res)
				c.Write(ctx, websocket.MessageText, b)
			}
		}
	}()
	waitUntil(t, "agent online", func() bool { return h.srv.Registry.IsOnline(id) })
	return fa
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func okReply(protocol.Command) *protocol.Result { r := protocol.ResultOK(nil); return &r }

func TestBulkActionPerDeviceStatuses(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()

	power := protocol.Capabilities{Monitoring: true, Power: true}
	ok := h.connectAgent(t, "pc-ok", power, true, okReply)
	noPower := h.connectAgent(t, "pc-nopower", protocol.Capabilities{Monitoring: true}, true, okReply)
	pending := h.connectAgent(t, "pc-pending", power, false, okReply)
	failing := h.connectAgent(t, "pc-fail", power, true, func(protocol.Command) *protocol.Result {
		r := protocol.ResultError(protocol.CodeError, errString("shutdown.exe failed"))
		return &r
	})
	offID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-off", Hostname: "pc-off"})
	h.srv.Devices.Update(ctx, offID, "pc-off", nil, true)

	var results []ActionResult
	code := h.do("POST", "/api/actions", map[string]any{
		"action":     "restart",
		"device_ids": []string{ok.id, noPower.id, pending.id, failing.id, offID, "dev_missing"},
	}, &results)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	want := map[string]string{
		ok.id: StatusOK, noPower.id: StatusUnsupported, pending.id: StatusNotApproved,
		failing.id: StatusError, offID: StatusOffline, "dev_missing": StatusNotFound,
	}
	for id, st := range want {
		if got[id].Status != st {
			t.Errorf("%s: status %q want %q (%+v)", id, got[id].Status, st, got[id])
		}
	}
	if !strings.Contains(got[failing.id].Error, "shutdown.exe failed") {
		t.Errorf("agent error not passed through: %+v", got[failing.id])
	}

	// Only devices that passed the checks received the command.
	ok.next(t, isAction(protocol.ActionRestart))
	noPower.none(t, protocol.ActionRestart)
	pending.none(t, protocol.ActionRestart)

	// One audit entry per resolved device (not for unknown ids).
	entries, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionRestartDevice})
	if len(entries) != 5 {
		t.Fatalf("audit entries = %d, want 5: %+v", len(entries), entries)
	}
	failures := 0
	for _, e := range entries {
		if e.Result == audit.ResultFailure {
			failures++
		}
	}
	if failures != 4 {
		t.Errorf("audit failures = %d, want 4", failures)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestActionByRoomAndValidation(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room A")

	power := protocol.Capabilities{Power: true}
	inRoom := h.connectAgent(t, "pc-1", power, true, okReply)
	other := h.connectAgent(t, "pc-2", power, true, okReply)
	h.srv.Devices.Update(ctx, inRoom.id, "pc-1", &room.ID, true)

	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{"action": "shutdown", "room_id": room.ID}, &results)
	if len(results) != 1 || results[0].DeviceID != inRoom.id || results[0].Status != StatusOK {
		t.Fatalf("room results: %+v", results)
	}
	inRoom.next(t, isAction(protocol.ActionShutdown))
	other.none(t, protocol.ActionShutdown)

	for name, body := range map[string]map[string]any{
		"unknown action": {"action": "format-disk", "device_ids": []string{inRoom.id}},
		"no targets":     {"action": "restart"},
		"both targets":   {"action": "restart", "device_ids": []string{inRoom.id}, "room_id": room.ID},
	} {
		if code := h.do("POST", "/api/actions", body, nil); code != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, code)
		}
	}
	missingRoom := int64(999)
	if code := h.do("POST", "/api/actions", map[string]any{"action": "restart", "room_id": missingRoom}, nil); code != http.StatusNotFound {
		t.Errorf("missing room: status %d", code)
	}
}

func TestRequestTimeoutAndDisconnect(t *testing.T) {
	h := newHarness(t)
	silent := h.connectAgent(t, "pc-silent", protocol.Capabilities{}, true, nil)

	if _, err := h.srv.agents.request(context.Background(), silent.id, protocol.ActionProcesses, nil, 100*time.Millisecond); err != errTimeout {
		t.Fatalf("expected timeout, got %v", err)
	}
	if _, err := h.srv.agents.request(context.Background(), "dev_nobody", protocol.ActionProcesses, nil, time.Second); err != errNotConnected {
		t.Fatalf("expected not connected, got %v", err)
	}

	// A disconnect fails the waiting request at once instead of at timeout.
	done := make(chan protocol.Result, 1)
	go func() {
		res, _ := h.srv.agents.request(context.Background(), silent.id, protocol.ActionProcesses, nil, 10*time.Second)
		done <- res
	}()
	<-silent.cmds
	silent.conn.Close(websocket.StatusNormalClosure, "")
	select {
	case res := <-done:
		if res.OK || !strings.Contains(res.Error, "disconnected") {
			t.Fatalf("got %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request not failed on disconnect")
	}
}

func TestDeviceProcesses(t *testing.T) {
	h := newHarness(t)
	h.login()
	procs := []protocol.ProcessInfo{{PID: 1, Name: "init", CPU: 0.5, RSS: 1024}, {PID: 42, Name: "exam-client.exe"}}
	fa := h.connectAgent(t, "pc-p", protocol.Capabilities{Processes: true}, true, func(protocol.Command) *protocol.Result {
		r := protocol.ResultOK(procs)
		return &r
	})
	var got []protocol.ProcessInfo
	if code := h.do("GET", "/api/devices/"+fa.id+"/processes", nil, &got); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(got) != 2 || got[1].Name != "exam-client.exe" {
		t.Fatalf("got %+v", got)
	}

	noProc := h.connectAgent(t, "pc-np", protocol.Capabilities{}, true, okReply)
	var errBody map[string]string
	if code := h.do("GET", "/api/devices/"+noProc.id+"/processes", nil, &errBody); code != http.StatusConflict || errBody["status"] != StatusUnsupported {
		t.Fatalf("unsupported: %d %v", code, errBody)
	}
}

func TestLockIsDesiredStateAndResentOnConnect(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	lockCaps := protocol.Capabilities{Lock: true}
	lockReply := func(applied bool, note string) func(protocol.Command) *protocol.Result {
		return func(protocol.Command) *protocol.Result {
			r := protocol.ResultOK(protocol.LockResult{Applied: applied, Note: note})
			return &r
		}
	}
	online := h.connectAgent(t, "pc-online", lockCaps, true, lockReply(true, ""))
	noUser := h.connectAgent(t, "pc-nouser", lockCaps, true, lockReply(false, "no user logged in; applies at login"))
	noLock := h.connectAgent(t, "pc-nolock", protocol.Capabilities{}, true, okReply)
	offID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-off", Hostname: "pc-off"})
	h.srv.Devices.Update(ctx, offID, "pc-off", nil, true)

	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{
		"action": "lock", "message": "Exam starts at 09:00",
		"device_ids": []string{online.id, noUser.id, noLock.id, offID},
	}, &results)
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	if got[online.id].Status != StatusOK || got[noUser.id].Status != StatusQueued || got[offID].Status != StatusQueued {
		t.Fatalf("results: %+v", results)
	}
	if !strings.Contains(got[noUser.id].Error, "no user logged in") {
		t.Errorf("note not passed through: %+v", got[noUser.id])
	}
	// pc-nolock has connected (LastSeen set) without lock capability.
	if got[noLock.id].Status != StatusUnsupported {
		t.Errorf("no-lock device: %+v", got[noLock.id])
	}
	// Each agent first gets the on-connect push of the stored state (unlocked).
	cmd := online.next(t, func(c protocol.Command) bool { return strings.Contains(string(c.Params), `"locked":true`) })
	if cmd.Action != protocol.ActionLockSet || !strings.Contains(string(cmd.Params), `"pc-online — Exam starts at 09:00"`) {
		t.Fatalf("lock command: %s %s", cmd.Action, cmd.Params)
	}

	// Desired state is stored, including for the offline device...
	d, _ := h.srv.Devices.Get(ctx, offID)
	if !d.LockDesired || d.LockMessage != "Exam starts at 09:00" {
		t.Fatalf("offline desired state: %+v", d)
	}
	// ...and delivered when it connects.
	off := h.connectAgent(t, "pc-off", lockCaps, true, lockReply(true, ""))
	cmd = off.next(t, func(c protocol.Command) bool { return c.Action == protocol.ActionLockSet })
	if !strings.Contains(string(cmd.Params), `"locked":true`) || !strings.Contains(string(cmd.Params), `"pc-off — Exam starts at 09:00"`) {
		t.Fatalf("on connect: %s %s", cmd.Action, cmd.Params)
	}

	// Renaming a locked device re-sends the lock with the new name.
	h.do("PATCH", "/api/devices/"+offID, map[string]any{"name": "Seat 12"}, nil)
	cmd = off.next(t, func(c protocol.Command) bool { return strings.Contains(string(c.Params), "Seat 12") })
	if !strings.Contains(string(cmd.Params), `"Seat 12 — Exam starts at 09:00"`) {
		t.Fatalf("after rename: %s", cmd.Params)
	}
	if d, _ = h.srv.Devices.Get(ctx, offID); d.LockMessage != "Exam starts at 09:00" {
		t.Fatalf("stored message changed: %q", d.LockMessage)
	}

	// Unlock clears the message and is audited per device.
	h.do("POST", "/api/actions", map[string]any{"action": "unlock", "device_ids": []string{offID}}, &results)
	d, _ = h.srv.Devices.Get(ctx, offID)
	if d.LockDesired || d.LockMessage != "" {
		t.Fatalf("after unlock: %+v", d)
	}
	locks, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionLockDevice})
	unlocks, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionUnlockDevice})
	if len(locks) != 4 || len(unlocks) != 1 {
		t.Fatalf("audit: %d locks, %d unlocks", len(locks), len(unlocks))
	}
}

func TestKeepAwakeRoomToggle(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Lab 1")
	awakeIs := func(on bool) func(protocol.Command) bool {
		return func(c protocol.Command) bool {
			var p protocol.KeepAwakeParams
			return c.Action == protocol.ActionKeepAwake && json.Unmarshal(c.Params, &p) == nil && p.On == on
		}
	}
	pc := h.connectAgent(t, "pc-a", protocol.Capabilities{KeepAwake: true}, true, okReply)
	h.srv.Devices.Update(ctx, pc.id, "PC-A", &room.ID, true)
	pc.next(t, awakeIs(false)) // stored state pushed on connect
	old := h.connectAgent(t, "pc-old", protocol.Capabilities{}, true, okReply)
	h.srv.Devices.Update(ctx, old.id, "PC-OLD", &room.ID, true)
	offID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-off", Hostname: "pc-off"})
	h.srv.Devices.Update(ctx, offID, "PC-OFF", &room.ID, true)

	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{"action": "keep_awake", "room_id": room.ID}, &results)
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	if got[pc.id].Status != StatusOK || got[offID].Status != StatusQueued || got[old.id].Status != StatusUnsupported {
		t.Fatalf("results: %+v", results)
	}
	pc.next(t, awakeIs(true))
	for _, id := range []string{pc.id, offID, old.id} {
		if d, _ := h.srv.Devices.Get(ctx, id); !d.KeepAwake {
			t.Fatalf("desired state not stored for %s", id)
		}
	}

	// The offline device gets it when it connects.
	off := h.connectAgent(t, "pc-off", protocol.Capabilities{KeepAwake: true}, true, okReply)
	off.next(t, awakeIs(true))

	h.do("POST", "/api/actions", map[string]any{"action": "allow_sleep", "device_ids": []string{pc.id}}, &results)
	pc.next(t, awakeIs(false))
	if on, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionKeepAwakeOn}); len(on) != 3 {
		t.Fatalf("audit on: %d", len(on))
	}
}

func TestNotifyShowsNamedMessage(t *testing.T) {
	h := newHarness(t)
	h.login()
	shown := func(protocol.Command) *protocol.Result {
		r := protocol.ResultOK(protocol.LockResult{Applied: true})
		return &r
	}
	pc := h.connectAgent(t, "pc-online", protocol.Capabilities{Notify: true}, true, shown)
	old := h.connectAgent(t, "pc-old", protocol.Capabilities{}, true, okReply)

	if code := h.do("POST", "/api/actions", map[string]any{"action": "notify", "message": "  ", "device_ids": []string{pc.id}}, nil); code != http.StatusBadRequest {
		t.Fatalf("empty message: %d", code)
	}
	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{
		"action": "notify", "message": "10 minutes left", "device_ids": []string{pc.id, old.id},
	}, &results)
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	if got[pc.id].Status != StatusOK || got[old.id].Status != StatusUnsupported {
		t.Fatalf("results: %+v", results)
	}
	cmd := pc.next(t, func(c protocol.Command) bool { return c.Action == protocol.ActionNotify })
	var p protocol.NotifyParams
	if json.Unmarshal(cmd.Params, &p) != nil || p.Text != "pc-online — 10 minutes left" {
		t.Fatalf("params: %s", cmd.Params)
	}
	entries, _ := h.srv.Audit.List(context.Background(), audit.Filter{Action: audit.ActionSendMessage})
	if len(entries) != 2 || !strings.Contains(entries[0].Detail+entries[1].Detail, "10 minutes left") {
		t.Fatalf("audit: %+v", entries)
	}
}
