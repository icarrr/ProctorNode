package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/protocol"
)

// browserHub fans live updates out to every open operator UI.
type browserHub struct {
	log     *slog.Logger
	mu      sync.Mutex
	clients map[*browserClient]struct{}
}

type browserClient struct {
	send chan []byte
}

func newBrowserHub(log *slog.Logger) *browserHub {
	return &browserHub{log: log, clients: map[*browserClient]struct{}{}}
}

// broadcast queues a message for every client. A client whose buffer is full
// is dropped (it reconnects and gets a fresh snapshot) so one slow tab cannot
// stall the console.
func (h *browserHub) broadcast(typ string, v any) {
	b, err := protocol.Encode(typ, "", v)
	if err != nil {
		h.log.Error("encode broadcast", "type", typ, "err", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c.send <- b:
		default:
			delete(h.clients, c)
			close(c.send)
		}
	}
}

func (h *browserHub) add(c *browserClient) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *browserHub) remove(c *browserClient) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c.send)
	}
	h.mu.Unlock()
}

// handleBrowserWS streams device updates. Same-origin only (default Accept
// behaviour), and the session cookie was already checked by requireUser.
func (s *Server) handleBrowserWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	client := &browserClient{send: make(chan []byte, 256)}
	s.browsers.add(client)
	defer s.browsers.remove(client)

	// The UI only listens; CloseRead handles pings/close and cancels ctx.
	ctx := conn.CloseRead(r.Context())

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case b, ok := <-client.send:
			if !ok {
				conn.Close(websocket.StatusTryAgainLater, "too slow")
				return
			}
			wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
