package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/discovery"
	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/tlspin"
)

// Agent runs the enroll → connect → heartbeat loop until its context ends.
type Agent struct {
	Store         *Store
	Log           *slog.Logger
	DiscoveryPort int
	FilesDir      string // default destination for received files

	// Optional overrides, used by tests.
	Capabilities func() protocol.Capabilities                        // default platform.Capabilities
	Power        platform.Power                                      // default platform.SystemPower
	PowerDelay   time.Duration                                       // default 3s
	FindSession  func() (platform.Session, bool, error)              // default platform.ActiveSession
	StartHelper  func(platform.Session) (platform.HelperProc, error) // default: this binary, session-helper
	Awake        platform.KeepAwake                                  // default platform.SystemKeepAwake
	WebPolicy    platform.WebPolicy                                  // default platform.SystemWebPolicy
	Executable   string                                              // own binary, default os.Executable
	SmokeTest    func(ctx context.Context, path string) error        // default: run "<path> version"
	Exit         func(code int)                                      // default os.Exit (after a self-update)

	sys systemInfo
	dl  *downloader
	sup *supervisor
	pm  *policyMonitor

	webMu sync.Mutex // serialises syncWebPolicy

	updating  atomic.Bool // an agent.update is running
	sumOnce   sync.Once
	binarySum string // SHA-256 of the running executable

	mu     sync.Mutex
	conn   *websocket.Conn // current console connection, nil while disconnected
	tiles  *tileWindow     // paces screen tiles on conn
	client *http.Client    // pinned HTTPS client for the console
}

func (a *Agent) setConn(c *websocket.Conn, client *http.Client, tiles *tileWindow) {
	a.mu.Lock()
	a.conn, a.tiles = c, tiles
	if client != nil {
		a.client = client
	}
	a.mu.Unlock()
}

func (a *Agent) currentClient() *http.Client {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.client
}

// emit sends an event if connected. Events lost while disconnected are
// recovered by the console resending unfinished work on reconnect.
func (a *Agent) emit(kind string, data any) {
	a.mu.Lock()
	c := a.conn
	a.mu.Unlock()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := write(ctx, c, protocol.TypeEvent, protocol.NewEvent(kind, data), ""); err != nil {
		a.Log.Debug("emit event", "kind", kind, "err", err)
	}
}

// errUnauthorized means the console rejected our credentials.
var errUnauthorized = errors.New("unauthorized")

// Run never returns until ctx is cancelled; every failure is retried with
// backoff so the service survives console restarts and network loss.
func (a *Agent) Run(ctx context.Context) error {
	a.sys = readSystemInfo()
	a.cleanupUpdate()
	if a.FilesDir == "" {
		a.FilesDir = platform.DefaultFilesDir(filepath.Dir(a.Store.Path()))
	}
	a.dl = newDownloader(a)
	go a.dl.run(ctx)
	a.sup = newSupervisor(a)
	if a.FindSession != nil {
		a.sup.findSession = a.FindSession
	}
	if a.StartHelper != nil {
		a.sup.start = a.StartHelper
	}
	a.sup.onFrame = a.forwardHelperFrame
	a.pm = &policyMonitor{a: a}
	go a.pm.run(ctx)
	// Keep-awake is desired state: hold it again after a reboot or restart,
	// before the console is even reachable.
	if st, err := a.Store.Load(); err == nil && st.KeepAwake {
		if err := a.awake().Set(true); err != nil {
			a.Log.Warn("keep-awake", "err", err)
		}
	}
	a.syncWebPolicy() // logs its own errors
	// The helper outlives ctx: it still has to make browsers drop the rules below.
	supCtx, stopSup := context.WithCancel(context.WithoutCancel(ctx))
	supDone := make(chan struct{})
	go func() { a.sup.run(supCtx); close(supDone) }()
	a.Log.Info("agent starting", "version", AgentVersion, "hostname", a.sys.Hostname, "os", a.sys.OSVersion,
		"state", a.Store.Path())

	backoff := newBackoff(time.Second, 30*time.Second)
	fails := 0
	for ctx.Err() == nil {
		err := a.step(ctx)
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			backoff.reset() // clean session ended (console restart); retry soon
			fails = 0
		} else {
			a.Log.Warn("connection problem", "err", err)
			if !errors.Is(err, errUnauthorized) {
				fails++
			}
			// The console may have a new IP (DHCP): look for its beacon.
			if fails >= relocateAfter && a.relocate(ctx) {
				fails = 0
				backoff.reset()
				continue
			}
		}
		sleep(ctx, backoff.next())
	}
	// A stopped agent hears no "exam finished", so it must not leave websites blocked.
	a.setWebFilters(nil, nil) // logs its own errors
	stopSup()
	<-supDone
	return nil
}

// relocateAfter is how many failed connects in a row start a beacon search.
const relocateAfter = 3

// relocateWait is how long one search listens; beacons come every 3 s.
var relocateWait = 10 * time.Second

// relocate listens for the pinned console's beacon and, if it now answers on
// another address, switches to it. Only the URL changes: the device keeps its
// id, token and pin, so it reconnects as the same approved device.
func (a *Agent) relocate(ctx context.Context) bool {
	st, err := a.Store.Load()
	if err != nil || a.DiscoveryPort <= 0 || st.ServerURL == "" || st.Fingerprint == "" ||
		st.Fingerprint == tlspin.PublicCA { // a public hostname never moves to a LAN address
		return false
	}
	dctx, cancel := context.WithTimeout(ctx, relocateWait)
	defer cancel()
	found, err := discovery.ListenFor(dctx, a.DiscoveryPort, func(f discovery.Found) bool {
		return f.Fingerprint != "" && tlspin.Equal(f.Fingerprint, st.Fingerprint)
	})
	if err != nil || strings.TrimRight(found.URL, "/") == strings.TrimRight(st.ServerURL, "/") {
		return false
	}
	if _, err := a.Store.Update(func(s *State) { s.ServerURL = found.URL }); err != nil {
		return false
	}
	a.Log.Warn("console moved to a new address", "from", st.ServerURL, "to", found.URL)
	return true
}

// step performs one attempt: find the console, enroll if needed, connect.
func (a *Agent) step(ctx context.Context) error {
	st, err := a.Store.Load()
	if err != nil {
		return err
	}

	if st.ServerURL == "" {
		if a.DiscoveryPort <= 0 {
			return errors.New("no server configured and discovery disabled; use --server")
		}
		a.Log.Info("no server configured; listening for console beacon", "udp_port", a.DiscoveryPort)
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		found, err := discovery.Listen(dctx, a.DiscoveryPort)
		cancel()
		if err != nil {
			return fmt.Errorf("discovery: %w", err)
		}
		if st.Fingerprint != "" && found.Fingerprint != "" && !tlspin.Equal(st.Fingerprint, found.Fingerprint) {
			return fmt.Errorf("discovered console at %s has fingerprint %s, expected %s; ignoring", found.URL, found.Fingerprint, st.Fingerprint)
		}
		a.Log.Info("console discovered", "url", found.URL)
		if st, err = a.Store.Update(func(s *State) { s.ServerURL = found.URL }); err != nil {
			return err
		}
	}

	client := a.httpClient(st)

	if st.DeviceID == "" || st.DeviceToken == "" {
		if err := a.register(ctx, client, st); err != nil {
			return fmt.Errorf("enroll: %w", err)
		}
		if st, err = a.Store.Load(); err != nil {
			return err
		}
	}

	err = a.connect(ctx, client, st)
	if errors.Is(err, errUnauthorized) {
		// Device was removed or re-registered elsewhere: drop credentials so
		// the next attempt registers again (as pending). The exam policy goes
		// too: a pending device gets no updates, so it would never be lifted.
		a.Log.Warn("console rejected device credentials; will re-enroll")
		a.Store.Update(func(s *State) { s.DeviceID, s.DeviceToken, s.StopHash, s.Policy = "", "", "", protocol.Policy{} })
		a.syncWebPolicy()
	}
	return err
}

// httpClient pins the console certificate. With no stored pin, the first
// certificate seen is trusted and saved (TOFU).
func (a *Agent) httpClient(st State) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlspin.Config(st.Fingerprint, func(fp string) {
		a.Log.Warn("trusting console certificate on first use; pass --fingerprint to verify it", "fingerprint", fp)
		a.Store.Update(func(s *State) { s.Fingerprint = fp })
	})
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

func (a *Agent) register(ctx context.Context, client *http.Client, st State) error {
	body, _ := json.Marshal(map[string]string{
		"machine_id": a.sys.MachineID,
		"hostname":   a.sys.Hostname,
		"os":         a.sys.OS,
		"os_version": a.sys.OSVersion,
		"arch":       a.sys.Arch,
		"agent_type": "native",
	})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(st.ServerURL, "/")+"/api/agent/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("console returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var out struct {
		DeviceID    string `json:"device_id"`
		DeviceToken string `json:"device_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.DeviceID == "" || out.DeviceToken == "" {
		return fmt.Errorf("invalid registration response: %v", err)
	}
	_, err = a.Store.Update(func(s *State) { s.DeviceID, s.DeviceToken = out.DeviceID, out.DeviceToken })
	if err == nil {
		a.Log.Info("registered with console; waiting for operator approval", "device_id", out.DeviceID)
	}
	return err
}

func wsURL(server string) (string, error) {
	u, err := url.Parse(strings.TrimRight(server, "/") + "/api/agent/ws")
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("server URL must start with https:// or http://, got %q", server)
	}
	return u.String(), nil
}

// connect holds one WebSocket session: hello, welcome, then heartbeats.
func (a *Agent) connect(ctx context.Context, client *http.Client, st State) error {
	u, err := wsURL(st.ServerURL)
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	c, resp, err := websocket.Dial(dctx, u, &websocket.DialOptions{
		HTTPClient: client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + st.DeviceID + ":" + st.DeviceToken}},
	})
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return errUnauthorized
		}
		return fmt.Errorf("dial %s: %w", st.ServerURL, err)
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	tiles := newTileWindow()
	a.setConn(c, client, tiles)
	defer func() {
		a.setConn(nil, nil, nil)
		tiles.close() // first: the helper can't obey while a tile blocks its pipe
		// Nobody can be watching or controlling through a dead connection.
		a.sup.SetScreen(nil)
		a.sup.Send(helperipc.TRemoteEnd, nil)
	}()

	if err := write(ctx, c, protocol.TypeHello, a.sys.hello(a.capabilities(), a.binarySHA256()), ""); err != nil {
		return err
	}

	interval := 5 * time.Second
	welcomed := make(chan protocol.Welcome, 1)
	readErr := make(chan error, 1)
	go func() { readErr <- a.readLoop(ctx, c, tiles, welcomed) }()

	collectTelemetry() // prime the CPU delta
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.Close(websocket.StatusGoingAway, "agent stopping")
			return nil
		case err := <-readErr:
			var ce websocket.CloseError
			if errors.As(err, &ce) && ce.Code == websocket.StatusPolicyViolation && strings.Contains(ce.Reason, "removed") {
				return errUnauthorized
			}
			return err
		case w := <-welcomed:
			if w.HeartbeatInterval > 0 && time.Duration(w.HeartbeatInterval)*time.Second != interval {
				interval = time.Duration(w.HeartbeatInterval) * time.Second
				t.Reset(interval)
			}
			if err := write(ctx, c, protocol.TypeHeartbeat, a.telemetry(), ""); err != nil {
				return err
			}
		case <-t.C:
			if err := write(ctx, c, protocol.TypeHeartbeat, a.telemetry(), ""); err != nil {
				return err
			}
		}
	}
}

func (a *Agent) readLoop(ctx context.Context, c *websocket.Conn, tiles *tileWindow, welcomed chan<- protocol.Welcome) error {
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			return err
		}
		env, err := protocol.Decode(msg)
		if err != nil {
			a.Log.Warn("bad message from console", "err", err)
			continue
		}
		switch env.Type {
		case protocol.TypeWelcome:
			var w protocol.Welcome
			if env.DecodePayload(&w) != nil {
				continue
			}
			if w.ScreenAck {
				tiles.enable()
			}
			if st, err := a.Store.Load(); err == nil && w.StopHash != "" && w.StopHash != st.StopHash {
				if _, err := a.Store.Update(func(s *State) { s.StopHash = w.StopHash }); err != nil {
					a.Log.Error("save stop code", "err", err)
				}
			}
			status := "PENDING approval"
			if w.Approved {
				status = "APPROVED"
			}
			a.Log.Info("connected to console", "device_name", w.DeviceName, "registration", status)
			select {
			case welcomed <- w:
			default:
			}
		case protocol.TypeCommand:
			go a.handleCommand(ctx, c, env)
		case protocol.TypeScreenAck:
			var ack protocol.ScreenAck
			if env.DecodePayload(&ack) == nil {
				tiles.ack(ack.Bytes)
			}
		case protocol.TypeInput:
			var ev protocol.InputEvent
			if env.DecodePayload(&ev) == nil && a.sup != nil {
				a.sup.Send(helperipc.TInput, ev)
			}
		default:
			a.Log.Debug("unhandled console message", "type", env.Type)
		}
	}
}

// write sends one message; id is set for command results.
func write(ctx context.Context, c *websocket.Conn, typ string, v any, id string) error {
	b, err := protocol.Encode(typ, id, v)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Write(wctx, websocket.MessageText, b)
}

// backoff is exponential with full jitter, so a room of agents does not
// reconnect in lock-step after the console restarts.
type backoff struct {
	min, max, cur time.Duration
}

func newBackoff(min, max time.Duration) *backoff { return &backoff{min: min, max: max, cur: min} }

func (b *backoff) next() time.Duration {
	d := b.cur
	b.cur = min(b.cur*2, b.max)
	return d/2 + rand.N(d/2+1)
}

func (b *backoff) reset() { b.cur = b.min }

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// telemetry adds desktop state (user, lock) to the system sample.
func (a *Agent) telemetry() protocol.Telemetry {
	t := collectTelemetry()
	if a.pm != nil {
		t.Violations = a.pm.violations()
	}
	if a.capabilities().KeepAwake {
		t.Awake = a.awake().Held()
	}
	if a.sup == nil {
		return t
	}
	hs := a.sup.Status()
	t.User, t.Locked = hs.User, hs.Locked
	t.Helper = hs.Caps.Lock || hs.Caps.Screen
	if st, err := a.Store.Load(); err == nil && st.Locked && !hs.Locked {
		t.LockNote = hs.Note
		if t.LockNote == "" {
			t.LockNote = "applying"
		}
	}
	return t
}

// stateChanged pushes a heartbeat at once so the console shows lock and
// session changes without waiting for the next interval.
func (a *Agent) stateChanged() {
	a.mu.Lock()
	c := a.conn
	a.mu.Unlock()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	write(ctx, c, protocol.TypeHeartbeat, a.telemetry(), "")
}

// forwardHelperFrame relays screen data from the helper to the console:
// tiles as binary WebSocket messages, size changes as screen.info events.
func (a *Agent) forwardHelperFrame(f helperipc.Frame) {
	switch {
	case f.Kind == helperipc.KindBinary:
		a.mu.Lock()
		c, tiles := a.conn, a.tiles
		a.mu.Unlock()
		if c == nil || !tiles.wait(len(f.Bin)) {
			return
		}
		// A write that times out closes the whole connection, so a slow link must
		// not reach this limit. Heartbeats and the console's read limit notice a
		// dead one.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.Write(ctx, websocket.MessageBinary, f.Bin)
	case f.Type == helperipc.TScreenInfo:
		var info protocol.ScreenInfo
		if f.Decode(&info) == nil {
			a.emit(protocol.EventScreenInfo, info)
		}
	}
}
