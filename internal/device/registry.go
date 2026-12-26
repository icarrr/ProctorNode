package device

import (
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/protocol"
)

// Status is the operator-facing health of a device (PRD §9).
type Status string

const (
	StatusOnline  Status = "online"
	StatusWarning Status = "warning"
	StatusOffline Status = "offline"
)

// Thresholds decide when a device turns Warning or Offline. The PRD leaves
// these open; defaults are documented in docs/MEMORY.md.
type Thresholds struct {
	CPUPercent   float64       // warning above this…
	MemPercent   float64       // …or this…
	DiskPercent  float64       // …or this (disk is instant, no sustain)
	Sustain      time.Duration // …for at least this long (CPU/RAM)
	OfflineAfter time.Duration // nothing received for this long = offline
}

// DefaultThresholds: warning at CPU/RAM > 90% for 60s or disk > 95%,
// offline after 3 missed 5-second heartbeats.
var DefaultThresholds = Thresholds{
	CPUPercent:   90,
	MemPercent:   90,
	DiskPercent:  95,
	Sustain:      60 * time.Second,
	OfflineAfter: 15 * time.Second,
}

// presence is the live state of one connected agent.
type presence struct {
	connected bool
	lastSeen  time.Time // last heartbeat or screen data
	telemetry *protocol.Telemetry
	overSince time.Time // when CPU/RAM first exceeded the threshold; zero if not over
	status    Status
	skewMs    *int64
}

// ComputeStatus derives the status from presence. Pure, for tests.
func ComputeStatus(p presence, now time.Time, th Thresholds) Status {
	if !p.connected || now.Sub(p.lastSeen) > th.OfflineAfter {
		return StatusOffline
	}
	if p.telemetry != nil && p.telemetry.DiskPercent > th.DiskPercent {
		return StatusWarning
	}
	if !p.overSince.IsZero() && now.Sub(p.overSince) >= th.Sustain {
		return StatusWarning
	}
	return StatusOnline
}

// Registry tracks which devices are connected and their latest telemetry.
// OnChange (if set) is called outside the lock whenever a device's live
// state changes, so the server can push updates to browsers.
type Registry struct {
	Thresholds Thresholds
	Now        func() time.Time
	OnChange   func(id string)

	mu      sync.Mutex
	devices map[string]*presence
}

func NewRegistry() *Registry {
	return &Registry{Thresholds: DefaultThresholds, Now: time.Now, devices: map[string]*presence{}}
}

func (r *Registry) notify(id string) {
	if r.OnChange != nil {
		r.OnChange(id)
	}
}

// Connected marks a device online.
func (r *Registry) Connected(id string) {
	r.mu.Lock()
	r.devices[id] = &presence{connected: true, lastSeen: r.Now(), status: StatusOnline}
	r.mu.Unlock()
	r.notify(id)
}

// Disconnected marks a device offline and drops its telemetry.
func (r *Registry) Disconnected(id string) {
	r.mu.Lock()
	delete(r.devices, id)
	r.mu.Unlock()
	r.notify(id)
}

// Heartbeat records telemetry and recomputes status.
func (r *Registry) Heartbeat(id string, t protocol.Telemetry) {
	now := r.Now()
	r.mu.Lock()
	p, ok := r.devices[id]
	if !ok {
		r.mu.Unlock()
		return // heartbeat from a connection we already dropped
	}
	p.lastSeen = now
	p.telemetry = &t
	if t.Time != 0 {
		skew := t.Time - now.UnixMilli() // LAN latency is negligible against the 5 s limit
		p.skewMs = &skew
	}
	over := t.CPUPercent > r.Thresholds.CPUPercent || t.MemPercent > r.Thresholds.MemPercent
	switch {
	case over && p.overSince.IsZero():
		p.overSince = now
	case !over:
		p.overSince = time.Time{}
	}
	p.status = ComputeStatus(*p, now, r.Thresholds)
	r.mu.Unlock()
	r.notify(id) // telemetry changed: always push
}

// Touch records that a device sent something other than a heartbeat: on a slow
// link heartbeats can be late while screen data still arrives.
// The next Sweep or heartbeat updates the status.
func (r *Registry) Touch(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.devices[id]; ok {
		p.lastSeen = r.Now()
	}
}

// Sweep re-evaluates every device; call it periodically so silent
// (half-open) connections turn offline. Returns ids whose status changed.
func (r *Registry) Sweep() []string {
	now := r.Now()
	var changed []string
	r.mu.Lock()
	for id, p := range r.devices {
		if s := ComputeStatus(*p, now, r.Thresholds); s != p.status {
			p.status = s
			changed = append(changed, id)
		}
	}
	r.mu.Unlock()
	for _, id := range changed {
		r.notify(id)
	}
	return changed
}

// Annotate fills the live fields of d.
func (r *Registry) Annotate(d *Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.devices[d.ID]
	if !ok {
		d.Online, d.Status, d.Telemetry, d.ClockSkewMs = false, StatusOffline, nil, nil
		return
	}
	d.ClockSkewMs = p.skewMs
	d.Status = p.status
	d.Online = p.status != StatusOffline
	if p.telemetry != nil {
		t := *p.telemetry
		d.Telemetry = &t
	}
}

// IsOnline reports whether a device currently has a live connection.
func (r *Registry) IsOnline(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.devices[id]
	return ok && p.status != StatusOffline
}
