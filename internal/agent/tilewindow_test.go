package agent

import (
	"testing"
	"time"
)

// blocked reports whether w.wait is still blocked after a moment, and
// returns the channel its result arrives on.
func blocked(w *tileWindow) (bool, chan bool) {
	res := make(chan bool, 1)
	go func() { res <- w.wait(1) }()
	select {
	case ok := <-res:
		res <- ok
		return false, res
	case <-time.After(50 * time.Millisecond):
		return true, res
	}
}

func TestTileWindow(t *testing.T) {
	// A console that never announced acks must not stop the stream.
	old := newTileWindow()
	old.wait(tileWindowBytes * 10)
	if b, _ := blocked(old); b {
		t.Fatal("blocked without ack support")
	}

	w := newTileWindow()
	w.enable()
	w.wait(tileWindowBytes + 1)
	b, res := blocked(w)
	if !b {
		t.Fatal("a full window did not block")
	}
	w.ack(32 << 10)
	if !<-res {
		t.Fatal("an ack must let the tile through")
	}

	w.wait(tileWindowBytes)
	if b, res = blocked(w); !b {
		t.Fatal("window should be full again")
	}
	w.close()
	if <-res {
		t.Fatal("a closed connection must drop the tile")
	}
}
