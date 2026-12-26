package agent

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

// slowLink is a TCP proxy whose upload (agent → console) is limited, like a
// lab uplink behind a tunnel.
type slowLink struct {
	addr   string
	conns  atomic.Int32
	paused atomic.Bool // nothing gets through while set
}

// newSlowLink forwards to target at bytesPerSec, buffering up to queue bytes
// on the way (the socket, router and tunnel buffers of a real link).
func newSlowLink(t *testing.T, target string, bytesPerSec, queue int) *slowLink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	l := &slowLink{addr: ln.Addr().String()}
	const chunk = 2048
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			in.(*net.TCPConn).SetReadBuffer(8 << 10)
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			l.conns.Add(1)
			go func() { io.Copy(in, out); in.Close() }()
			q := make(chan []byte, queue/chunk)
			go func() {
				defer close(q)
				for {
					b := make([]byte, chunk)
					n, err := in.Read(b)
					if err != nil {
						return
					}
					q <- b[:n]
				}
			}()
			go func() {
				defer out.Close()
				for b := range q {
					for l.paused.Load() {
						time.Sleep(20 * time.Millisecond)
					}
					time.Sleep(time.Duration(len(b)) * time.Second / time.Duration(bytesPerSec))
					out.Write(b) // after an error, keep draining q so its reader ends
				}
			}()
		}
	}()
	return l
}

// TestScreenOnSlowLinkStaysOnline: streaming a busy screen over a link that is
// far too slow for it must lower the frame rate, not take the device offline.
func TestScreenOnSlowLinkStaysOnline(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 30 s")
	}
	for _, tc := range []struct {
		name  string
		queue int
		stall time.Duration
	}{
		{"link stalls for a few seconds", 0, 7 * time.Second},
		{"link buffers a lot", 1 << 20, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testSlowLink(t, tc.queue, tc.stall)
		})
	}
}

func testSlowLink(t *testing.T, queue int, stall time.Duration) {
	c := newConsole(t)
	link := newSlowLink(t, strings.TrimPrefix(c.ts.URL, "https://"), 32<<10, queue)
	statePath := filepath.Join(t.TempDir(), "overlay")
	store, _ := runAgent(t, State{ServerURL: "https://" + link.addr}, func(a *Agent) {
		a.Capabilities = func() protocol.Capabilities {
			return protocol.Capabilities{Monitoring: true, Screen: true}
		}
		a.FindSession = func() (platform.Session, bool, error) {
			return platform.Session{Kind: platform.SessionWindows, ID: "1", User: "student"}, true, nil
		}
		a.StartHelper = func(platform.Session) (platform.HelperProc, error) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
			cmd.Env = append(os.Environ(), "PN_FAKE_HELPER=1", "PN_FAKE_NOISE=1", "PN_FAKE_STATE="+statePath)
			return platform.StartExec(cmd)
		}
	})
	var id string
	waitFor(t, "online", func() bool {
		st, _ := store.Load()
		id = st.DeviceID
		return id != "" && c.registry.IsOnline(id)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.devices.Update(ctx, id, "PC-001", nil, true)
	hc := c.operator(t)
	url := "wss" + strings.TrimPrefix(c.ts.URL, "https") + "/api/screen/ws?profile=thumb&devices=" + id
	viewer, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.CloseNow()
	var tiles atomic.Int32
	go func() {
		for {
			typ, _, err := viewer.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				tiles.Add(1)
			}
		}
	}()
	waitFor(t, "first tiles", func() bool { return tiles.Load() > 0 })

	conns := link.conns.Load()
	start := time.Now()
	var stalled bool
	var lastBeat int64
	beatAt := start
	for time.Since(start) < 30*time.Second {
		if stall > 0 && !stalled && time.Since(start) > 3*time.Second {
			stalled = true
			link.paused.Store(true)
			time.AfterFunc(stall, func() { link.paused.Store(false) })
		}
		c.registry.Sweep()
		if !c.registry.IsOnline(id) {
			t.Fatalf("device offline after %s", time.Since(start).Round(time.Second))
		}
		if n := link.conns.Load(); n != conns {
			t.Fatalf("agent reconnected after %s", time.Since(start).Round(time.Second))
		}
		d, _ := c.devices.Get(ctx, id)
		c.registry.Annotate(&d)
		if d.Telemetry != nil && d.Telemetry.Time != lastBeat {
			// Sent-to-received delay: how far behind everything on this link is.
			if late := time.Now().UnixMilli() - d.Telemetry.Time; stall == 0 && late > 8000 {
				t.Fatalf("heartbeat arrived %d ms late", late)
			}
			lastBeat, beatAt = d.Telemetry.Time, time.Now()
		}
		if gap := time.Since(beatAt); gap > 20*time.Second {
			t.Fatalf("no heartbeat for %s", gap.Round(time.Second))
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := tiles.Load(); n < 50 {
		t.Fatalf("only %d tiles in 30 s", n)
	}
}
