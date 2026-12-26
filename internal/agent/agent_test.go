package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/server"
	"github.com/icarrr/proctornode/internal/tlspin"
)

type console struct {
	ts       *httptest.Server
	files    *filetransfer.Store
	auth     *auth.Service
	devices  *device.Store
	registry *device.Registry
}

func newConsole(t *testing.T) *console {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &console{auth: auth.New(db), devices: device.NewStore(db), registry: device.NewRegistry(),
		files: filetransfer.New(db, filepath.Join(t.TempDir(), "files"))}
	srv := server.New(server.Server{
		Auth: c.auth, Audit: audit.New(db), Devices: c.devices, Registry: c.registry,
		Files: c.files,
		Exams: exam.New(db),
		Log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	c.ts = httptest.NewTLSServer(srv.Handler())
	t.Cleanup(c.ts.Close)
	return c
}

// operator logs in through the real API and returns a client with the session.
func (c *console) operator(t *testing.T) *http.Client {
	t.Helper()
	if _, err := c.auth.CreateUser(context.Background(), "admin", "correct-horse", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	hc := c.ts.Client()
	hc.Jar = jar
	resp, err := hc.Post(c.ts.URL+"/api/login", "application/json",
		strings.NewReader(`{"username":"admin","password":"correct-horse"}`))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("login: %v %v", err, resp)
	}
	resp.Body.Close()
	return hc
}

// operatorDelete removes a device through the real operator API, which also
// closes the agent's socket.
func (c *console) operatorDelete(t *testing.T, hc *http.Client, id string) {
	t.Helper()
	req, _ := http.NewRequest("DELETE", c.ts.URL+"/api/devices/"+id, nil)
	resp, err := hc.Do(req)
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("delete: %v %v", err, resp)
	}
	resp.Body.Close()
}

func runAgent(t *testing.T, st State, configure ...func(*Agent)) (*Store, context.CancelFunc) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, f := range configure {
		f(a)
	}
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return store, cancel
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAgentEnrollsWithPinnedCertAndReportsTelemetry(t *testing.T) {
	c := newConsole(t)
	fp := tlspin.Fingerprint(c.ts.Certificate().Raw)

	store, _ := runAgent(t, State{ServerURL: c.ts.URL, Fingerprint: fp})

	var id string
	waitFor(t, "enrollment", func() bool {
		st, _ := store.Load()
		id = st.DeviceID
		return id != ""
	})
	waitFor(t, "device online with telemetry", func() bool {
		d := device.Device{ID: id}
		c.registry.Annotate(&d)
		return d.Online && d.Telemetry != nil
	})
	d, err := c.devices.Get(context.Background(), id)
	if err != nil || d.Approved || !d.Capabilities.Monitoring || d.OS == "" {
		t.Fatalf("stored device: %+v err=%v", d, err)
	}

	// Once approved, the agent asks for the console's stop code and follows changes.
	hc := c.operator(t)
	call := func(method, path, body string) {
		t.Helper()
		req, _ := http.NewRequest(method, c.ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s %s: %v %v", method, path, err, resp)
		}
		resp.Body.Close()
	}
	first, err := c.devices.StopCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	call("POST", "/api/devices/"+id+"/approve", `{"name":"PC-1"}`)
	waitFor(t, "stop code hash", func() bool {
		st, _ := store.Load()
		return st.StopHash != "" && st.StopAllowed(first)
	})
	call("PUT", "/api/stop-code", `{"code":"exam-2026"}`)
	waitFor(t, "the new stop code to replace the old one", func() bool {
		st, _ := store.Load()
		return st.StopAllowed("exam2026") && !st.StopAllowed(first)
	})

	// Removing the device makes the agent register again (enrollment is
	// open) as a new pending device with fresh credentials.
	st, _ := store.Load()
	oldToken := st.DeviceToken
	c.operatorDelete(t, hc, id)
	waitFor(t, "re-enrollment", func() bool {
		st, _ := store.Load()
		return st.DeviceToken != "" && st.DeviceToken != oldToken
	})
}

func TestAgentRefusesWrongFingerprint(t *testing.T) {
	c := newConsole(t)

	store, _ := runAgent(t, State{ServerURL: c.ts.URL, Fingerprint: tlspin.Fingerprint([]byte("not it"))})
	time.Sleep(1500 * time.Millisecond)
	st, _ := store.Load()
	if st.DeviceID != "" {
		t.Fatal("agent enrolled with a console whose certificate did not match the pin")
	}
	list, _ := c.devices.List(context.Background())
	if len(list) != 0 {
		t.Fatalf("console has %d devices", len(list))
	}
}

func TestAgentTrustOnFirstUseStoresFingerprint(t *testing.T) {
	c := newConsole(t)

	store, _ := runAgent(t, State{ServerURL: c.ts.URL})
	want := tlspin.Fingerprint(c.ts.Certificate().Raw)
	waitFor(t, "pinned fingerprint", func() bool {
		st, _ := store.Load()
		return tlspin.Equal(st.Fingerprint, want) && st.DeviceID != ""
	})
}

func TestBackoffBounds(t *testing.T) {
	b := newBackoff(time.Second, 8*time.Second)
	for i := 0; i < 10; i++ {
		if d := b.next(); d < 0 || d > 8*time.Second {
			t.Fatalf("backoff %v out of range", d)
		}
	}
	b.reset()
	if d := b.next(); d > time.Second {
		t.Fatalf("after reset: %v", d)
	}
}

func TestWSURL(t *testing.T) {
	cases := map[string]string{
		"https://10.0.0.1:8443":  "wss://10.0.0.1:8443/api/agent/ws",
		"http://localhost:8080/": "ws://localhost:8080/api/agent/ws",
	}
	for in, want := range cases {
		got, err := wsURL(in)
		if err != nil || got != want {
			t.Errorf("wsURL(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := wsURL("ftp://x"); err == nil {
		t.Error("expected error for ftp scheme")
	}
}

type fakePower struct {
	mu        sync.Mutex
	restarts  int
	shutdowns int
}

func (p *fakePower) Restart() error  { p.mu.Lock(); p.restarts++; p.mu.Unlock(); return nil }
func (p *fakePower) Shutdown() error { p.mu.Lock(); p.shutdowns++; p.mu.Unlock(); return nil }
func (p *fakePower) counts() (int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restarts, p.shutdowns
}

func TestAgentExecutesOperatorCommands(t *testing.T) {
	c := newConsole(t)
	ctx := context.Background()
	power := &fakePower{}

	store, _ := runAgent(t, State{ServerURL: c.ts.URL}, func(a *Agent) {
		a.Power = power
		a.PowerDelay = 10 * time.Millisecond
		a.Capabilities = func() protocol.Capabilities {
			return protocol.Capabilities{Monitoring: true, Processes: true, Power: true}
		}
	})
	var id string
	waitFor(t, "online", func() bool {
		st, _ := store.Load()
		id = st.DeviceID
		return id != "" && c.registry.IsOnline(id)
	})
	if _, err := c.devices.Update(ctx, id, "PC-001", nil, true); err != nil {
		t.Fatal(err)
	}
	hc := c.operator(t)

	// Restart via the bulk endpoint: acked, then executed after PowerDelay.
	resp, err := hc.Post(c.ts.URL+"/api/actions", "application/json",
		strings.NewReader(`{"action":"restart","device_ids":["`+id+`"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var results []struct{ Status, Error string }
	json.NewDecoder(resp.Body).Decode(&results)
	resp.Body.Close()
	if len(results) != 1 || results[0].Status != "ok" {
		t.Fatalf("restart results: %+v", results)
	}
	waitFor(t, "fake restart", func() bool { r, _ := power.counts(); return r == 1 })

	// Process list comes from the real machine and includes this test process.
	resp, err = hc.Get(c.ts.URL + "/api/devices/" + id + "/processes")
	if err != nil {
		t.Fatal(err)
	}
	var procs []protocol.ProcessInfo
	json.NewDecoder(resp.Body).Decode(&procs)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(procs) == 0 {
		t.Fatalf("processes: status %d, %d entries", resp.StatusCode, len(procs))
	}
	self := false
	for _, p := range procs {
		if p.PID == int32(os.Getpid()) {
			self = true
		}
	}
	if !self {
		t.Error("own process missing from the list")
	}
}

func TestDispatchRejectsUnsupported(t *testing.T) {
	a := &Agent{
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Capabilities: func() protocol.Capabilities { return protocol.Capabilities{} },
		Power:        &fakePower{},
	}
	for _, action := range []string{protocol.ActionRestart, protocol.ActionShutdown, protocol.ActionProcesses, protocol.ActionNotify, "bogus"} {
		res := a.dispatch(context.Background(), protocol.Command{Action: action})
		if res.OK || res.Code != protocol.CodeUnsupported {
			t.Errorf("%s: %+v", action, res)
		}
	}
	if r, s := a.Power.(*fakePower).counts(); r+s != 0 {
		t.Fatal("power called despite missing capability")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func decodeJSON(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}

type fakeAwake struct {
	mu   sync.Mutex
	on   bool
	sets int
}

func (f *fakeAwake) Set(on bool) error { f.mu.Lock(); f.on = on; f.sets++; f.mu.Unlock(); return nil }
func (f *fakeAwake) Held() bool        { f.mu.Lock(); defer f.mu.Unlock(); return f.on }

func TestKeepAwakeCommandPersistsAndReports(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	aw := &fakeAwake{}
	a := &Agent{
		Store:        store,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Capabilities: func() protocol.Capabilities { return protocol.Capabilities{KeepAwake: true} },
		Awake:        aw,
	}
	on, _ := json.Marshal(protocol.KeepAwakeParams{On: true})
	if res := a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionKeepAwake, Params: on}); !res.OK {
		t.Fatalf("keep awake: %+v", res)
	}
	if st, _ := store.Load(); !st.KeepAwake || !aw.Held() {
		t.Fatalf("not held/persisted: %+v held=%v", st, aw.Held())
	}
	if !a.telemetry().Awake {
		t.Fatal("telemetry does not report awake")
	}
	off, _ := json.Marshal(protocol.KeepAwakeParams{On: false})
	a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionKeepAwake, Params: off})
	if st, _ := store.Load(); st.KeepAwake || aw.Held() {
		t.Fatal("not released")
	}

	// Without the capability the command is refused and nothing is touched.
	a.Capabilities = func() protocol.Capabilities { return protocol.Capabilities{} }
	before := aw.sets
	if res := a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionKeepAwake, Params: on}); res.OK || res.Code != protocol.CodeUnsupported {
		t.Fatalf("unsupported: %+v", res)
	}
	if aw.sets != before {
		t.Fatal("keep-awake changed despite missing capability")
	}
}

func TestKeepAwakeReappliedAtStart(t *testing.T) {
	c := newConsole(t)
	aw := &fakeAwake{}
	runAgent(t, State{ServerURL: c.ts.URL, KeepAwake: true}, func(a *Agent) {
		a.Awake = aw
		a.Capabilities = func() protocol.Capabilities { return protocol.Capabilities{KeepAwake: true} }
	})
	waitFor(t, "held after start", aw.Held)
}

func TestNotifyWithoutHelperReportsNotShown(t *testing.T) {
	a := &Agent{
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		Capabilities: func() protocol.Capabilities { return protocol.Capabilities{Notify: true} },
	}
	p, _ := json.Marshal(protocol.NotifyParams{Text: "PC-1 — hi"})
	res := a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionNotify, Params: p})
	var lr protocol.LockResult
	if !res.OK || json.Unmarshal(res.Data, &lr) != nil || lr.Applied || lr.Note == "" {
		t.Fatalf("no helper: %+v %+v", res, lr)
	}
	if res := a.dispatch(context.Background(), protocol.Command{Action: protocol.ActionNotify}); res.Code != protocol.CodeBadRequest {
		t.Fatalf("empty params: %+v", res)
	}
}

func TestRelocateFollowsPinnedConsoleBeacon(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.Update(func(s *State) {
		s.ServerURL, s.Fingerprint, s.DeviceID, s.DeviceToken = "https://10.255.255.1:8443", "aa:bb", "dev_1", "tok"
	})
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DiscoveryPort: port}
	old := relocateWait
	relocateWait = 2 * time.Second
	t.Cleanup(func() { relocateWait = old })

	// A beacon from another console first, then ours; both from 127.0.0.1.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		conn, err := net.Dial("udp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			conn.Write([]byte(`{"service":"proctornode-console","version":1,"scheme":"https","port":9443,"fingerprint":"cc:dd"}`))
			conn.Write([]byte(`{"service":"proctornode-console","version":1,"scheme":"https","port":8443,"fingerprint":"AA:BB"}`))
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	if !a.relocate(context.Background()) {
		t.Fatal("did not relocate")
	}
	st, _ := store.Load()
	if st.ServerURL != "https://127.0.0.1:8443" || st.DeviceID != "dev_1" || st.DeviceToken != "tok" || st.Fingerprint != "aa:bb" {
		t.Fatalf("state after move: %+v", st)
	}
	// Same address again: nothing to do.
	if a.relocate(context.Background()) {
		t.Fatal("relocated to the same address")
	}
}

func TestStopAllowed(t *testing.T) {
	st := State{StopHash: auth.HashToken("4F7A92C1")}
	for code, want := range map[string]bool{
		"4F7A92C1": true, "4f7a-92c1": true, " 4F7A 92C1\r\n": true,
		"": false, "4F7A92C": false, "4F7A92C2": false, st.StopHash: false,
	} {
		if got := st.StopAllowed(code); got != want {
			t.Errorf("StopAllowed(%q) = %v, want %v", code, got, want)
		}
	}
	if !(State{}).StopAllowed("") {
		t.Error("an agent that never got a code must stop without one")
	}
}
