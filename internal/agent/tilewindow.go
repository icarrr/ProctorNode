package agent

import (
	"sync"

	"github.com/icarrr/proctornode/internal/protocol"
)

// tileWindowBytes is how much screen data may be on its way to the console
// without an ack. Without a limit, a link slower than the screen fills every
// buffer up to the console: the picture lags by many seconds and heartbeats
// queue behind it. It is 4 acks (protocol.ScreenAckEvery), enough for about
// 2.5 MB/s at a 50 ms round trip.
const tileWindowBytes = 4 * protocol.ScreenAckEvery

// tileWindow paces the tiles of one console connection. While wait blocks,
// the helper's pipe fills up and it captures fewer frames.
type tileWindow struct {
	mu          sync.Mutex
	cond        *sync.Cond
	enabled     bool // the console sends acks (Welcome.ScreenAck)
	closed      bool
	sent, acked int64
}

func newTileWindow() *tileWindow {
	w := &tileWindow{}
	w.cond = sync.NewCond(&w.mu)
	return w
}

// wait blocks until n more bytes may be sent and counts them. It reports
// false when the connection ended.
func (w *tileWindow) wait(n int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for !w.closed && w.enabled && w.sent-w.acked > tileWindowBytes {
		w.cond.Wait()
	}
	w.sent += int64(n)
	return !w.closed
}

func (w *tileWindow) enable() {
	w.mu.Lock()
	w.enabled = true
	w.mu.Unlock()
}

// ack records the total the console has received on this connection.
func (w *tileWindow) ack(total int64) {
	w.mu.Lock()
	w.acked = max(w.acked, total)
	w.mu.Unlock()
	w.cond.Broadcast()
}

func (w *tileWindow) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.cond.Broadcast()
}
