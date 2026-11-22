package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

// TestRemoteScreenEndToEnd runs the whole MVP 3 path except the OS calls:
// console ⇄ agent service ⇄ helper child process (fake desktop) ⇄ viewer.
func TestRemoteScreenEndToEnd(t *testing.T) {
	c := newConsole(t)
	ctx := context.Background()
	token, _, _ := c.auth.CreateEnrollmentToken(ctx, "test", 0)
	statePath := filepath.Join(t.TempDir(), "overlay")

	store, _ := runAgent(t, State{ServerURL: c.ts.URL, EnrollmentToken: token}, func(a *Agent) {
		a.Capabilities = func() protocol.Capabilities {
			return protocol.Capabilities{Monitoring: true, Lock: true, Screen: true, Input: true}
		}
		a.FindSession = func() (platform.Session, bool, error) {
			return platform.Session{Kind: platform.SessionWindows, ID: "1", User: "student"}, true, nil
		}
		a.StartHelper = func(platform.Session) (platform.HelperProc, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "PN_FAKE_HELPER=1", "PN_FAKE_STATE="+statePath)
			return platform.StartExec(cmd)
		}
	})
	var id string
	waitFor(t, "online", func() bool {
		st, _ := store.Load()
		id = st.DeviceID
		return id != "" && c.registry.IsOnline(id)
	})
	c.devices.Update(ctx, id, "PC-001", nil, true)
	hc := c.operator(t)

	// Logged-in user reaches the console through telemetry.
	waitFor(t, "session user in telemetry", func() bool {
		d, _ := c.devices.Get(ctx, id)
		c.registry.Annotate(&d)
		return d.Telemetry != nil && d.Telemetry.User == "student"
	})

	url := "wss" + strings.TrimPrefix(c.ts.URL, "https") + "/api/screen/ws?profile=focus&devices=" + id
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	var gotInfo bool
	tiles := 0
	deadline := time.Now().Add(10 * time.Second)
	for (!gotInfo || tiles < 20) && time.Now().Before(deadline) {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		typ, msg, err := conn.Read(rctx)
		cancel()
		if err != nil {
			t.Fatalf("viewer read: %v", err)
		}
		if typ == websocket.MessageBinary {
			if binary.BigEndian.Uint16(msg[2:]) != 1 {
				t.Fatalf("stream id %d", binary.BigEndian.Uint16(msg[2:]))
			}
			tiles++
			continue
		}
		var m map[string]any
		json.Unmarshal(msg, &m)
		if m["type"] == "screen.info" && m["width"].(float64) == 320 {
			gotInfo = true
		}
	}
	// 320×200 → 5×4 tiles in the keyframe.
	if !gotInfo || tiles < 20 {
		t.Fatalf("info=%v tiles=%d", gotInfo, tiles)
	}

	// Remote control: banner on the client, input delivered.
	send := func(m map[string]any) {
		b, _ := json.Marshal(m)
		conn.Write(ctx, websocket.MessageText, b)
	}
	send(map[string]any{"type": "remote.start", "device_id": id})
	send(map[string]any{"type": "input", "device_id": id, "event": map[string]any{"kind": "key", "code": "KeyQ", "down": true}})
	waitFor(t, "banner and input on the client", func() bool {
		banner, _ := os.ReadFile(statePath + ".banner")
		input, _ := os.ReadFile(statePath + ".input")
		return strings.Contains(string(banner), "Operator: admin") && strings.Contains(string(input), "key:KeyQ")
	})

	// Closing the viewer ends the session and hides the banner.
	conn.Close(websocket.StatusNormalClosure, "")
	waitFor(t, "banner hidden", func() bool {
		// Banner("") appends an empty line: the file ends "…admin\n\n".
		banner, _ := os.ReadFile(statePath + ".banner")
		return strings.HasSuffix(string(banner), "admin\n\n")
	})
}
