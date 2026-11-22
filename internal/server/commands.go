package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/protocol"
)

var (
	errNotConnected = errors.New("agent not connected")
	errTimeout      = errors.New("agent did not answer in time")
)

type pendingRequest struct {
	deviceID string
	ch       chan protocol.Result // buffered(1); receives exactly one result
}

// request sends a command to one agent and waits for its Result.
// A transport problem returns an error; an agent-side failure returns a
// Result with OK=false.
func (h *agentHub) request(ctx context.Context, deviceID, action string, params any, timeout time.Duration) (protocol.Result, error) {
	cmd := protocol.Command{Action: action}
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return protocol.Result{}, err
		}
		cmd.Params = b
	}

	h.mu.Lock()
	c := h.conns[deviceID]
	if c == nil {
		h.mu.Unlock()
		return protocol.Result{}, errNotConnected
	}
	h.seq++
	id := "c" + strconv.FormatUint(h.seq, 36)
	ch := make(chan protocol.Result, 1)
	h.pending[id] = pendingRequest{deviceID: deviceID, ch: ch}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.pending, id)
		h.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	b, err := protocol.Encode(protocol.TypeCommand, id, cmd)
	if err != nil {
		return protocol.Result{}, err
	}
	if err := c.Write(ctx, websocket.MessageText, b); err != nil {
		return protocol.Result{}, fmt.Errorf("send command: %w", err)
	}
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return protocol.Result{}, errTimeout
	}
}

// resolve delivers a Result to its waiter. Results for unknown ids (already
// timed out) or from a different device than the request went to are dropped.
func (h *agentHub) resolve(deviceID, id string, res protocol.Result) {
	h.mu.Lock()
	p, ok := h.pending[id]
	if ok && p.deviceID == deviceID {
		delete(h.pending, id)
	}
	h.mu.Unlock()
	if ok && p.deviceID == deviceID {
		p.ch <- res
	}
}

// failPendingLocked fails every request waiting on deviceID. Caller holds h.mu.
func (h *agentHub) failPendingLocked(deviceID, reason string) {
	for id, p := range h.pending {
		if p.deviceID == deviceID {
			delete(h.pending, id)
			p.ch <- protocol.Result{Code: protocol.CodeError, Error: reason}
		}
	}
}

// forEach runs fn for every item with at most limit in flight.
func forEach[T any](items []T, limit int, fn func(T)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, limit)
	for _, it := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(it T) {
			defer func() { <-sem; wg.Done() }()
			fn(it)
		}(it)
	}
	wg.Wait()
}
