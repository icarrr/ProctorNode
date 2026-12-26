package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/protocol"
)

type harness struct {
	t   *testing.T
	srv *Server
	ts  *httptest.Server
	c   *http.Client // operator client with cookie jar
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "srv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := New(Server{
		Auth:     auth.New(db),
		Audit:    audit.New(db),
		Devices:  device.NewStore(db),
		Registry: device.NewRegistry(),
		Files:    filetransfer.New(db, filepath.Join(t.TempDir(), "files")),
		Exams:    exam.New(db),
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return &harness{t: t, srv: srv, ts: ts, c: &http.Client{Jar: jar}}
}

// do sends a JSON request and decodes the JSON response into out (if non-nil).
func (h *harness) do(method, path string, body, out any) int {
	h.t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, h.ts.URL+path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.c.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (h *harness) login() {
	h.t.Helper()
	if _, err := h.srv.Auth.CreateUser(context.Background(), "admin", "correct-horse", auth.RoleAdmin); err != nil {
		h.t.Fatal(err)
	}
	if code := h.do("POST", "/api/login", map[string]string{"username": "admin", "password": "correct-horse"}, nil); code != 200 {
		h.t.Fatalf("login: %d", code)
	}
}

func TestOperatorRoutesRequireLogin(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"/api/devices", "/api/rooms", "/api/audit", "/api/me", "/api/stop-code"} {
		if code := h.do("GET", p, nil, nil); code != http.StatusUnauthorized {
			t.Errorf("%s without session: %d", p, code)
		}
	}
	if code := h.do("PUT", "/api/stop-code", stopCode{"HACKED2026"}, nil); code != http.StatusUnauthorized {
		t.Errorf("change stop code without session: %d", code)
	}
	if code := h.do("POST", "/api/login", map[string]string{"username": "x", "password": "y"}, nil); code != http.StatusUnauthorized {
		t.Errorf("bad login: %d", code)
	}
}

func TestCSRFGuard(t *testing.T) {
	h := newHarness(t)
	h.login()

	// Form-encoded POST (what a cross-site HTML form would send).
	req, _ := http.NewRequest("POST", h.ts.URL+"/api/rooms", strings.NewReader("name=Evil"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, _ := h.c.Do(req)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", resp.StatusCode)
	}
	// Foreign Origin.
	req, _ = http.NewRequest("POST", h.ts.URL+"/api/rooms", strings.NewReader(`{"name":"Evil"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	resp, _ = h.c.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign origin: %d", resp.StatusCode)
	}
}

func TestEnrollConnectApproveFlow(t *testing.T) {
	h := newHarness(t)
	h.login()

	// Operator creates a room. No enrollment token: registration is open.
	var room device.Room
	if code := h.do("POST", "/api/rooms", map[string]string{"name": "Room A"}, &room); code != 201 {
		t.Fatalf("create room: %d", code)
	}

	// Agent registers without a token and lands as pending.
	agent := &http.Client{}
	post := func(body any) (*http.Response, registerResponse) {
		b, _ := json.Marshal(body)
		resp, err := agent.Post(h.ts.URL+"/api/agent/register", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var rr registerResponse
		json.NewDecoder(resp.Body).Decode(&rr)
		return resp, rr
	}
	resp, reg := post(registerRequest{MachineID: "m1", Hostname: "PC-023", OS: "windows"})
	if resp.StatusCode != 200 || reg.DeviceID == "" || reg.DeviceToken == "" {
		t.Fatalf("register: %d %+v", resp.StatusCode, reg)
	}

	// Browser live feed.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http")
	bws, _, err := websocket.Dial(ctx, wsURL+"/api/ws", &websocket.DialOptions{HTTPClient: h.c})
	if err != nil {
		t.Fatal("browser ws:", err)
	}
	defer bws.CloseNow()

	// Agent WS: wrong token rejected.
	if _, _, err := websocket.Dial(ctx, wsURL+"/api/agent/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + reg.DeviceID + ":wrong"}},
	}); err == nil {
		t.Fatal("agent ws accepted a wrong token")
	}
	aws, _, err := websocket.Dial(ctx, wsURL+"/api/agent/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + reg.DeviceID + ":" + reg.DeviceToken}},
	})
	if err != nil {
		t.Fatal("agent ws:", err)
	}
	defer aws.CloseNow()

	send := func(typ string, v any) {
		b, _ := protocol.Encode(typ, "", v)
		if err := aws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	send(protocol.TypeHello, protocol.Hello{ProtocolVersion: protocol.Version, Hostname: "PC-023", OS: "windows", AgentType: "native",
		OSVersion: "Windows 11", Capabilities: protocol.Capabilities{Monitoring: true}})

	readWelcome := func() protocol.Welcome {
		_, msg, err := aws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		env, _ := protocol.Decode(msg)
		var w protocol.Welcome
		if env.Type != protocol.TypeWelcome || env.DecodePayload(&w) != nil {
			t.Fatalf("expected welcome, got %s", msg)
		}
		return w
	}
	w := readWelcome()
	if w.Approved || w.HeartbeatInterval != 5 {
		t.Fatalf("welcome: %+v", w)
	}
	if w.StopHash != "" {
		t.Fatal("a pending device got the stop code hash")
	}
	send(protocol.TypeHeartbeat, protocol.Telemetry{CPUPercent: 24, MemPercent: 48, DiskPercent: 63, UptimeSeconds: 100})

	// Browser receives a device.update with telemetry.
	waitUpdate := func(pred func(device.Device) bool) device.Device {
		for {
			_, msg, err := bws.Read(ctx)
			if err != nil {
				t.Fatal("browser read:", err)
			}
			env, _ := protocol.Decode(msg)
			if env.Type != "device.update" {
				continue
			}
			var d device.Device
			env.DecodePayload(&d)
			if pred(d) {
				return d
			}
		}
	}
	d := waitUpdate(func(d device.Device) bool { return d.Telemetry != nil })
	if !d.Online || d.Telemetry.CPUPercent != 24 || d.OSVersion != "Windows 11" || d.Approved {
		t.Fatalf("live device: %+v", d)
	}

	// Approve with name and room; agent is told.
	var approved device.Device
	code := h.do("POST", "/api/devices/"+reg.DeviceID+"/approve", deviceUpdate{Name: "PC-023", RoomID: &room.ID}, &approved)
	if code != 200 || !approved.Approved || approved.RoomID == nil || !approved.Online {
		t.Fatalf("approve: %d %+v", code, approved)
	}
	var stop stopCode
	h.do("GET", "/api/stop-code", nil, &stop)
	if w := readWelcome(); !w.Approved || w.DeviceName != "PC-023" || stop.Code == "" || w.StopHash != auth.HashToken(stop.Code) {
		t.Fatalf("welcome after approve: %+v, stop code %q", w, stop.Code)
	}

	// A new stop code reaches the connected agent.
	if code := h.do("PUT", "/api/stop-code", stopCode{"bad"}, nil); code != 400 {
		t.Fatalf("short stop code: %d", code)
	}
	if code := h.do("PUT", "/api/stop-code", stopCode{"exam-2026"}, &stop); code != 200 || stop.Code != "EXAM2026" {
		t.Fatalf("change stop code: %d %q", code, stop.Code)
	}
	for { // approving also pushes commands
		_, msg, err := aws.Read(ctx)
		if err != nil {
			t.Fatal("no welcome with the new stop code:", err)
		}
		env, _ := protocol.Decode(msg)
		var w protocol.Welcome
		if env.Type == protocol.TypeWelcome && env.DecodePayload(&w) == nil && w.StopHash == auth.HashToken("EXAM2026") {
			break
		}
	}

	// Agent disconnects → offline.
	aws.Close(websocket.StatusNormalClosure, "")
	waitUpdate(func(d device.Device) bool { return !d.Online })

	// Audit trail.
	var entries []audit.Entry
	h.do("GET", "/api/audit", nil, &entries)
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action] = true
		if strings.Contains(e.Target+e.Detail, "EXAM2026") {
			t.Errorf("audit shows the stop code: %+v", e)
		}
	}
	for _, a := range []string{audit.ActionLogin, audit.ActionCreateRoom, audit.ActionChangeStopCode, audit.ActionDeviceRegistered, audit.ActionApproveDevice} {
		if !seen[a] {
			t.Errorf("audit missing %s (have %v)", a, seen)
		}
	}

	// Remove device: token stops working.
	if code := h.do("DELETE", "/api/devices/"+reg.DeviceID, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if _, _, err := websocket.Dial(ctx, wsURL+"/api/agent/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + reg.DeviceID + ":" + reg.DeviceToken}},
	}); err == nil {
		t.Fatal("deleted device could still connect")
	}
}

func TestAgentWSSubprotocolAuth(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id, token, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "cb-1", Hostname: "chromebook", AgentType: "chromeos"})
	h.srv.Devices.Update(ctx, id, "chromebook", nil, true)
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/agent/ws"

	cred := base64.RawURLEncoding.EncodeToString([]byte(id + ":" + token))
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{Subprotocols: []string{"proctornode", "pn-auth." + cred}})
	if err != nil {
		t.Fatal("subprotocol auth:", err)
	}
	if c.Subprotocol() != "proctornode" {
		t.Fatalf("server selected %q; the credential entry must never be echoed", c.Subprotocol())
	}
	b, _ := protocol.Encode(protocol.TypeHello, "", protocol.Hello{ProtocolVersion: protocol.Version, AgentType: "chromeos"})
	c.Write(ctx, websocket.MessageText, b)
	_, msg, err := c.Read(ctx)
	if err != nil || !strings.Contains(string(msg), protocol.TypeWelcome) || strings.Contains(string(msg), "stop_hash") {
		t.Fatalf("want a welcome without the stop code hash for an approved browser agent: %s (%v)", msg, err)
	}
	c.CloseNow()

	bad := base64.RawURLEncoding.EncodeToString([]byte(id + ":wrong"))
	if _, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{Subprotocols: []string{"proctornode", "pn-auth." + bad}}); err == nil {
		t.Fatal("wrong token accepted via subprotocol")
	}
}

func TestLoginThrottling(t *testing.T) {
	h := newHarness(t)
	h.srv.Auth.CreateUser(context.Background(), "admin", "correct-horse", auth.RoleAdmin)
	bad := map[string]string{"username": "admin", "password": "wrong-guess"}
	for i := 1; i <= 5; i++ {
		if code := h.do("POST", "/api/login", bad, nil); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	// Locked: even the right password is refused from this IP.
	if code := h.do("POST", "/api/login", map[string]string{"username": "admin", "password": "correct-horse"}, nil); code != http.StatusTooManyRequests {
		t.Fatalf("after 5 failures: %d", code)
	}
	if list, _ := h.srv.Audit.List(context.Background(), audit.Filter{Action: audit.ActionLoginThrottled}); len(list) != 1 {
		t.Fatalf("throttle audit entries: %d", len(list))
	}
}

func TestOperatorManagement(t *testing.T) {
	h := newHarness(t)
	h.login()

	var users []auth.User
	h.do("GET", "/api/users", nil, &users)
	if len(users) != 1 || users[0].Username != "admin" {
		t.Fatalf("users: %+v", users)
	}
	var op auth.User
	if code := h.do("POST", "/api/users", map[string]string{"username": "proctor1", "password": "short"}, nil); code != http.StatusBadRequest {
		t.Fatalf("short password: %d", code)
	}
	if code := h.do("POST", "/api/users", map[string]string{"username": "proctor1", "password": "long-enough"}, &op); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if code := h.do("POST", "/api/users", map[string]string{"username": "proctor1", "password": "long-enough"}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate: %d", code)
	}

	// Cannot delete yourself; can delete others.
	if code := h.do("DELETE", "/api/users/"+itoa(users[0].ID), nil, nil); code != http.StatusConflict {
		t.Fatalf("self delete: %d", code)
	}
	if code := h.do("DELETE", "/api/users/"+itoa(op.ID), nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete other: %d", code)
	}

	// Change own password: wrong current refused; right one keeps you logged in.
	if code := h.do("POST", "/api/me/password", map[string]string{"current": "nope", "new": "new-password-1"}, nil); code != http.StatusForbidden {
		t.Fatalf("wrong current: %d", code)
	}
	if code := h.do("POST", "/api/me/password", map[string]string{"current": "correct-horse", "new": "new-password-1"}, nil); code != http.StatusNoContent {
		t.Fatalf("change: %d", code)
	}
	if code := h.do("GET", "/api/me", nil, nil); code != 200 {
		t.Fatalf("session after password change: %d", code)
	}
	if _, _, err := h.srv.Auth.Login(context.Background(), "admin", "new-password-1"); err != nil {
		t.Fatal("new password does not work")
	}
}

func TestRenameAndResetOperator(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	changed := 0
	h.srv.OnCredentialsChanged = func() { changed++ }
	h.login()
	var me auth.User
	h.do("GET", "/api/me", nil, &me)
	sari, _ := h.srv.Auth.CreateUser(ctx, "sari", "password-1", auth.RoleAdmin)

	// Rename yourself (the first-run "admin"): the session keeps working under the new name.
	var renamed auth.User
	if code := h.do("PATCH", "/api/users/"+itoa(me.ID), map[string]string{"username": "budi"}, &renamed); code != 200 || renamed.Username != "budi" {
		t.Fatalf("rename: %d %+v", code, renamed)
	}
	h.do("GET", "/api/me", nil, &me)
	if me.Username != "budi" {
		t.Fatalf("me after rename: %+v", me)
	}
	if code := h.do("PATCH", "/api/users/"+itoa(me.ID), map[string]string{"username": "sari"}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate rename: %d", code)
	}
	if code := h.do("PATCH", "/api/users/999", map[string]string{"username": "x"}, nil); code != http.StatusNotFound {
		t.Fatalf("missing: %d", code)
	}

	// Reset another operator's password; your own goes through /api/me/password.
	if code := h.do("POST", "/api/users/"+itoa(sari.ID)+"/password", map[string]string{"password": "password-2"}, nil); code != http.StatusNoContent {
		t.Fatalf("reset: %d", code)
	}
	if _, _, err := h.srv.Auth.Login(ctx, "sari", "password-1"); err == nil {
		t.Fatal("old password still works")
	}
	if _, _, err := h.srv.Auth.Login(ctx, "sari", "password-2"); err != nil {
		t.Fatal("new password does not work")
	}
	if code := h.do("POST", "/api/users/"+itoa(me.ID)+"/password", map[string]string{"password": "password-3"}, nil); code != http.StatusConflict {
		t.Fatalf("self reset: %d", code)
	}
	if changed != 2 {
		t.Fatalf("OnCredentialsChanged ran %d times, want 2", changed)
	}
	entries, _ := h.srv.Audit.List(ctx, audit.Filter{})
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action] = true
	}
	if !seen[audit.ActionRenameUser] || !seen[audit.ActionResetPassword] {
		t.Fatalf("audit: %+v", seen)
	}
}

func TestDeleteLastUserRefused(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	u, _ := h.srv.Auth.CreateUser(ctx, "solo", "long-enough", auth.RoleAdmin)
	if _, err := h.srv.Auth.DeleteUser(ctx, u.ID); err != auth.ErrLastUser {
		t.Fatalf("got %v", err)
	}
}

func TestOpenEnrollmentGuards(t *testing.T) {
	h := newHarness(t)
	register := func(machineID string) int {
		b, _ := json.Marshal(registerRequest{MachineID: machineID, Hostname: "PC-" + machineID})
		resp, err := http.Post(h.ts.URL+"/api/agent/register", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := register("m1"); code != 200 {
		t.Fatalf("register: %d", code)
	}
	list, _ := h.srv.Devices.List(context.Background())
	if len(list) != 1 || list[0].Approved {
		t.Fatalf("new device must be pending: %+v", list)
	}
	id := list[0].ID

	// Only an operator may approve or block.
	if code := h.do("POST", "/api/devices/"+id+"/approve", deviceUpdate{Name: "x"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous approve: %d", code)
	}
	if code := h.do("POST", "/api/devices/"+id+"/block", map[string]any{}, nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous block: %d", code)
	}

	h.login()
	if code := h.do("POST", "/api/devices/"+id+"/block", map[string]any{}, nil); code != http.StatusNoContent {
		t.Fatalf("block: %d", code)
	}
	if code := register("m1"); code != http.StatusForbidden {
		t.Fatalf("blocked machine: %d, want 403", code)
	}
	var blocked []device.BlockedMachine
	if code := h.do("GET", "/api/blocked-machines", nil, &blocked); code != 200 || len(blocked) != 1 || blocked[0].MachineID != "m1" {
		t.Fatalf("blocked list: %d %+v", code, blocked)
	}
	if code := h.do("DELETE", "/api/blocked-machines/m1", nil, nil); code != http.StatusNoContent {
		t.Fatalf("unblock: %d", code)
	}
	if code := register("m1"); code != 200 {
		t.Fatalf("unblocked machine: %d", code)
	}

	// Per-IP rate limit: 3 registrations so far, the limit is 60 per window.
	for i := 0; i < 57; i++ {
		register("x" + strconv.Itoa(i))
	}
	if code := register("over"); code != http.StatusTooManyRequests {
		t.Fatalf("rate limit: %d, want 429", code)
	}

	var entries []audit.Entry
	h.do("GET", "/api/audit", nil, &entries)
	seen := map[string]bool{}
	for _, e := range entries {
		seen[e.Action] = true
	}
	for _, a := range []string{audit.ActionBlockDevice, audit.ActionUnblockDevice} {
		if !seen[a] {
			t.Errorf("audit missing %s", a)
		}
	}
}
