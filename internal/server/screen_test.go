package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/remote"
)

type viewer struct {
	t    *testing.T
	conn *websocket.Conn
	text chan map[string]any
	bin  chan []byte
}

func (h *harness) openViewer(t *testing.T, devices, profile string) *viewer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/screen/ws?devices=" + devices + "&profile=" + profile
	c, _, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPClient: h.c})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	v := &viewer{t: t, conn: c, text: make(chan map[string]any, 64), bin: make(chan []byte, 64)}
	go func() {
		for {
			typ, msg, err := c.Read(context.Background())
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				v.bin <- msg
				continue
			}
			var m map[string]any
			json.Unmarshal(msg, &m)
			v.text <- m
		}
	}()
	return v
}

func (v *viewer) expect(typ string) map[string]any {
	v.t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m := <-v.text:
			if m["type"] == typ {
				return m
			}
		case <-timeout:
			v.t.Fatalf("timed out waiting for %s", typ)
		}
	}
}

func (v *viewer) sendJSON(m map[string]any) {
	b, _ := json.Marshal(m)
	v.conn.Write(context.Background(), websocket.MessageText, b)
}

func screenStart(width int) func(protocol.Command) bool {
	return func(c protocol.Command) bool {
		var p protocol.ScreenParams
		return c.Action == protocol.ActionScreenStart && json.Unmarshal(c.Params, &p) == nil && p.Width == width
	}
}

func TestScreenRelayAndProfiles(t *testing.T) {
	h := newHarness(t)
	h.login()
	pc := h.connectAgent(t, "pc-1", protocol.Capabilities{Screen: true, Input: true}, true, okReply)

	thumb := h.openViewer(t, pc.id, "thumb")
	streams := thumb.expect("screen.streams")["streams"].([]any)
	if s0 := streams[0].(map[string]any); s0["id"].(float64) != 1 || s0["error"] != nil {
		t.Fatalf("streams: %+v", streams)
	}
	pc.next(t, screenStart(640))

	// Info and tiles reach the viewer, tiles stamped with its stream id.
	pc.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventScreenInfo, protocol.ScreenInfo{Width: 640, Height: 360}))
	if info := thumb.expect("screen.info"); info["width"].(float64) != 640 || info["stream"].(float64) != 1 {
		t.Fatalf("info: %+v", info)
	}
	tile := append(protocol.FrameHeader{Kind: protocol.FrameScreenTile, Seq: 1, W: 64, H: 64}.MarshalBinary(), 0xFF, 0xD8)
	pc.conn.Write(context.Background(), websocket.MessageBinary, tile)
	select {
	case b := <-thumb.bin:
		if binary.BigEndian.Uint16(b[2:]) != 1 || len(b) != len(tile) {
			t.Fatalf("tile: %v", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no tile relayed")
	}

	// A focus viewer escalates capture; closing it drops back; closing all stops.
	focus := h.openViewer(t, pc.id, "focus")
	focus.expect("screen.streams")
	pc.next(t, screenStart(1280))
	focus.conn.Close(websocket.StatusNormalClosure, "")
	pc.next(t, screenStart(640))
	thumb.conn.Close(websocket.StatusNormalClosure, "")
	pc.next(t, func(c protocol.Command) bool { return c.Action == protocol.ActionScreenStop })
}

// agentRead returns the payload of the next message of type typ.
func agentRead(t *testing.T, c *websocket.Conn, typ string, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, msg, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v", typ, err)
		}
		if env, _ := protocol.Decode(msg); env.Type == typ {
			if err := env.DecodePayload(v); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}

// TestAgentScreenAckAndReplacement: the console acks screen data, and a new
// connection is welcomed at once although the old one no longer answers.
func TestAgentScreenAckAndReplacement(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id, token, err := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-1", Hostname: "pc-1", AgentType: "native"})
	if err != nil {
		t.Fatal(err)
	}
	dial := func() *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.ts.URL, "http")+"/api/agent/ws", &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + id + ":" + token}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		b, _ := protocol.Encode(protocol.TypeHello, "", protocol.Hello{Hostname: "pc-1", AgentType: "native"})
		c.Write(ctx, websocket.MessageText, b)
		var w protocol.Welcome
		agentRead(t, c, protocol.TypeWelcome, &w)
		if !w.ScreenAck {
			t.Fatal("welcome does not announce screen acks")
		}
		return c
	}
	dial() // never read again: like a PC whose network dropped
	c := dial()

	half := make([]byte, protocol.ScreenAckEvery/2+1)
	copy(half, protocol.FrameHeader{Kind: protocol.FrameScreenTile}.MarshalBinary())
	for range 2 {
		if err := c.Write(ctx, websocket.MessageBinary, half); err != nil {
			t.Fatal(err)
		}
	}
	var ack protocol.ScreenAck
	agentRead(t, c, protocol.TypeScreenAck, &ack)
	if ack.Bytes != int64(2*len(half)) {
		t.Fatalf("acked %d bytes, sent %d", ack.Bytes, 2*len(half))
	}
}

func TestScreenRejectsUnsupportedAndUnknown(t *testing.T) {
	h := newHarness(t)
	h.login()
	noScreen := h.connectAgent(t, "pc-ns", protocol.Capabilities{}, true, okReply)
	v := h.openViewer(t, noScreen.id+",dev_missing", "thumb")
	streams := v.expect("screen.streams")["streams"].([]any)
	if streams[0].(map[string]any)["error"] == nil || streams[1].(map[string]any)["error"] != "device not found" {
		t.Fatalf("streams: %+v", streams)
	}
	if code := h.do("GET", "/api/screen/ws", nil, nil); code != 400 {
		t.Fatalf("no devices: %d", code)
	}
}

func TestRemoteSessionOwnershipAndAudit(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	pc := h.connectAgent(t, "pc-1", protocol.Capabilities{Screen: true, Input: true}, true, okReply)

	owner := h.openViewer(t, pc.id, "focus")
	owner.expect("screen.streams")
	other := h.openViewer(t, pc.id, "focus")
	other.expect("screen.streams")

	move := map[string]any{"type": "input", "device_id": pc.id, "event": map[string]any{"kind": "move", "x": 0.5, "y": 0.5}}

	// No session: input is dropped.
	owner.sendJSON(move)
	select {
	case ev := <-pc.inputs:
		t.Fatalf("input without session reached the agent: %+v", ev)
	case <-time.After(300 * time.Millisecond):
	}

	owner.sendJSON(map[string]any{"type": "remote.start", "device_id": pc.id})
	owner.expect("remote.started")
	begin := pc.next(t, func(c protocol.Command) bool { return c.Action == protocol.ActionRemoteBegin })
	if !strings.Contains(string(begin.Params), `"operator":"admin"`) {
		t.Fatalf("remote.begin params: %s", begin.Params)
	}

	// Second operator cannot take over, and its input is ignored.
	other.sendJSON(map[string]any{"type": "remote.start", "device_id": pc.id})
	if e := other.expect("remote.error"); !strings.Contains(e["error"].(string), "already being controlled") {
		t.Fatalf("takeover: %+v", e)
	}
	other.sendJSON(move)
	owner.sendJSON(map[string]any{"type": "input", "device_id": pc.id, "event": map[string]any{"kind": "key", "code": "KeyA", "down": true}})
	select {
	case ev := <-pc.inputs:
		if ev.Kind != protocol.InputKey || ev.Code != "KeyA" {
			t.Fatalf("expected only the owner's key event first, got %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner input not forwarded")
	}

	// Closing the owner's viewer ends the session.
	owner.conn.Close(websocket.StatusNormalClosure, "")
	pc.next(t, func(c protocol.Command) bool { return c.Action == protocol.ActionRemoteEnd })
	waitUntil(t, "audit end", func() bool {
		ended, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionRemoteEnd})
		return len(ended) == 1 && strings.Contains(ended[0].Detail, "viewer closed")
	})
	// The refused takeover is rejected before reaching the agent, so only
	// the real session is audited.
	started, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionRemoteStart})
	if len(started) != 1 || started[0].Result != audit.ResultSuccess {
		t.Fatalf("start audit entries: %+v", started)
	}
}

// A wall switching pages closes one viewer and opens the next at once. The
// agent must end up capturing, never with a stop that overtook the start.
func TestScreenViewerSwapEndsCapturing(t *testing.T) {
	h := newHarness(t)
	h.login()
	pc := h.connectAgent(t, "pc-swap", protocol.Capabilities{Screen: true}, true, okReply)

	v := h.openViewer(t, pc.id, "thumb")
	v.expect("screen.streams")
	pc.next(t, screenStart(640))
	for i := 0; i < 20; i++ {
		// Like the browser: close the old socket, then open the new one at once.
		v.conn.Close(websocket.StatusNormalClosure, "")
		v = h.openViewer(t, pc.id, "thumb")
	}
	v.expect("screen.streams")

	// Let every queued command reach the agent, then look at the last one.
	time.Sleep(500 * time.Millisecond)
	last := ""
	for {
		select {
		case c := <-pc.cmds:
			if c.Action == protocol.ActionScreenStart || c.Action == protocol.ActionScreenStop {
				last = c.Action
			}
			continue
		default:
		}
		break
	}
	if last == protocol.ActionScreenStop {
		t.Fatal("agent left stopped while a viewer is watching")
	}
}

// A Screen Wall page refreshes all at once: 25 full thumb frames must fit in
// a stalled viewer's queue, and once it is full the next tile is dropped for
// that viewer only, without blocking the agent's read loop or other viewers.
func TestViewerQueueHoldsPageBurstAndDropsWhenFull(t *testing.T) {
	s := newHarness(t).srv
	newViewer := func() *screenViewer {
		return &screenViewer{streams: map[string]uint16{}, send: make(chan viewerMsg, viewerQueue), gone: make(chan struct{})}
	}
	slow, fast := newViewer(), newViewer()
	var ids []string
	for i := range maxScreenStreams {
		id := fmt.Sprintf("dev-%02d", i)
		ids = append(ids, id)
		slow.streams[id], fast.streams[id] = uint16(i+1), uint16(i+1)
		s.screens.subs[id] = map[*screenViewer]bool{slow: true, fast: true}
	}
	frame := make([]byte, protocol.FrameHeaderSize+4)
	perFrame := (remote.Thumb.Width / remote.TileSize) * (remote.Thumb.Width*3/4/remote.TileSize + 1) // 4:3 screen
	for _, id := range ids {
		for range perFrame {
			s.onScreenFrame(id, frame)
		}
	}
	if want := maxScreenStreams * perFrame; len(slow.send) != want || len(fast.send) != want {
		t.Fatalf("page burst: queued slow=%d fast=%d, want %d each", len(slow.send), len(fast.send), want)
	}

	for len(slow.send) < cap(slow.send) {
		slow.send <- viewerMsg{}
	}
	for len(fast.send) > 0 {
		<-fast.send
	}
	done := make(chan struct{})
	go func() { s.onScreenFrame(ids[0], frame); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("onScreenFrame blocked on a full viewer queue")
	}
	if len(fast.send) != 1 {
		t.Fatalf("fast viewer got %d tiles while the slow one was full, want 1", len(fast.send))
	}
}
