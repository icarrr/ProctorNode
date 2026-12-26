package device

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/protocol"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "dev.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db)
}

func TestRegisterAuthenticateApprove(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	id, token, err := s.Register(ctx, Registration{MachineID: "m1", Hostname: "PC-023", OS: "windows"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Authenticate(ctx, id, token)
	if err != nil {
		t.Fatal(err)
	}
	if d.Approved || d.Name != "PC-023" {
		t.Fatalf("new device: %+v", d)
	}
	if _, err := s.Authenticate(ctx, id, "wrong"); err == nil {
		t.Fatal("wrong token accepted")
	}

	room, err := s.CreateRoom(ctx, "Room A")
	if err != nil {
		t.Fatal(err)
	}
	d, err = s.Update(ctx, id, "PC-023", &room.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Approved || d.RoomID == nil || *d.RoomID != room.ID {
		t.Fatalf("after approve: %+v", d)
	}

	// Re-registration rotates the token and resets approval, keeps name/room.
	id2, token2, err := s.Register(ctx, Registration{MachineID: "m1", Hostname: "PC-023-new"})
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id {
		t.Fatalf("re-registration created a new id %s", id2)
	}
	if _, err := s.Authenticate(ctx, id, token); err == nil {
		t.Fatal("old token still valid after re-registration")
	}
	d, err = s.Authenticate(ctx, id, token2)
	if err != nil {
		t.Fatal(err)
	}
	if d.Approved || d.Name != "PC-023" || d.RoomID == nil {
		t.Fatalf("after re-register: %+v", d)
	}
}

func TestRoomsAndDelete(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if _, err := s.CreateRoom(ctx, " "); !errors.Is(err, ErrNameRequired) {
		t.Fatalf("empty name: %v", err)
	}
	a, _ := s.CreateRoom(ctx, "Room A")
	if _, err := s.CreateRoom(ctx, "Room A"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate: %v", err)
	}
	id, _, _ := s.Register(ctx, Registration{MachineID: "m1", Hostname: "PC-1"})
	s.Update(ctx, id, "PC-1", &a.ID, true)

	rooms, _ := s.ListRooms(ctx)
	if len(rooms) != 1 || rooms[0].DeviceCount != 1 {
		t.Fatalf("rooms: %+v", rooms)
	}
	missing := int64(999)
	if _, err := s.Update(ctx, id, "PC-1", &missing, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown room: %v", err)
	}

	if err := s.DeleteRoom(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	d, _ := s.Get(ctx, id)
	if d.RoomID != nil {
		t.Fatal("device should be unassigned after room delete")
	}

	if err := s.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestComputeStatus(t *testing.T) {
	now := time.Unix(1000, 0)
	th := DefaultThresholds
	tel := func(cpu, mem, disk float64) *protocol.Telemetry {
		return &protocol.Telemetry{CPUPercent: cpu, MemPercent: mem, DiskPercent: disk}
	}
	cases := []struct {
		name string
		p    presence
		want Status
	}{
		{"disconnected", presence{}, StatusOffline},
		{"stale heartbeat", presence{connected: true, lastSeen: now.Add(-20 * time.Second)}, StatusOffline},
		{"healthy", presence{connected: true, lastSeen: now, telemetry: tel(20, 40, 50)}, StatusOnline},
		{"cpu spike not sustained", presence{connected: true, lastSeen: now, telemetry: tel(99, 40, 50), overSince: now.Add(-10 * time.Second)}, StatusOnline},
		{"cpu sustained", presence{connected: true, lastSeen: now, telemetry: tel(99, 40, 50), overSince: now.Add(-61 * time.Second)}, StatusWarning},
		{"disk full", presence{connected: true, lastSeen: now, telemetry: tel(10, 10, 97)}, StatusWarning},
	}
	for _, c := range cases {
		if got := ComputeStatus(c.p, now, th); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestRegistryLifecycle(t *testing.T) {
	clock := time.Unix(1000, 0)
	r := NewRegistry()
	r.Now = func() time.Time { return clock }
	var notified []string
	r.OnChange = func(id string) { notified = append(notified, id) }

	r.Connected("d1")
	r.Heartbeat("d1", protocol.Telemetry{CPUPercent: 95})
	d := Device{ID: "d1"}
	r.Annotate(&d)
	if d.Status != StatusOnline || d.Telemetry == nil {
		t.Fatalf("after first heartbeat: %+v", d)
	}

	clock = clock.Add(61 * time.Second)
	r.Heartbeat("d1", protocol.Telemetry{CPUPercent: 95})
	r.Annotate(&d)
	if d.Status != StatusWarning {
		t.Fatalf("sustained CPU: %s", d.Status)
	}

	// Screen data alone keeps a device online while its heartbeats are late.
	clock = clock.Add(14 * time.Second)
	r.Touch("d1")
	clock = clock.Add(14 * time.Second)
	if r.Sweep(); !r.IsOnline("d1") {
		t.Fatal("offline although screen data arrived 14 s ago")
	}

	// Silent connection goes offline on sweep.
	clock = clock.Add(20 * time.Second)
	if changed := r.Sweep(); len(changed) != 1 {
		t.Fatalf("sweep changed %v", changed)
	}
	if r.IsOnline("d1") {
		t.Fatal("should be offline after missed heartbeats")
	}

	r.Disconnected("d1")
	r.Heartbeat("d1", protocol.Telemetry{}) // ignored, no panic
	r.Touch("d1")
	r.Annotate(&d)
	if d.Online || d.Telemetry != nil {
		t.Fatalf("after disconnect: %+v", d)
	}
	if len(notified) < 4 {
		t.Fatalf("expected notifications, got %v", notified)
	}
}

func TestBlockAndPendingCap(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	id, _, err := s.Register(ctx, Registration{MachineID: "m1", Hostname: "PC-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Block(ctx, id, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("blocked device still stored: %v", err)
	}
	if _, _, err := s.Register(ctx, Registration{MachineID: "m1"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blocked machine registered: %v", err)
	}
	list, _ := s.ListBlocked(ctx)
	if len(list) != 1 || list[0].MachineID != "m1" || list[0].Hostname != "PC-1" || list[0].BlockedBy != "admin" {
		t.Fatalf("blocked list: %+v", list)
	}
	if _, err := s.Unblock(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Unblock(ctx, "m1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unblock: %v", err)
	}
	if _, _, err := s.Register(ctx, Registration{MachineID: "m1"}); err != nil {
		t.Fatalf("unblocked machine: %v", err)
	}

	// Fill the pending queue (m1 is already pending).
	for i := 1; i < MaxPending; i++ {
		if _, _, err := s.Register(ctx, Registration{MachineID: "fill-" + strconv.Itoa(i)}); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, _, err := s.Register(ctx, Registration{MachineID: "one-too-many"}); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("over the cap: %v", err)
	}
	// A known machine may still re-register at the cap.
	if _, _, err := s.Register(ctx, Registration{MachineID: "m1"}); err != nil {
		t.Fatalf("known machine at the cap: %v", err)
	}
}

func TestSetStopCode(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, ctx := NewStore(db), context.Background()
	if code, err := s.StopCode(ctx); err != nil || len(code) != 8 {
		t.Fatalf("first code %q, %v", code, err)
	}
	if code, err := s.SetStopCode(ctx, " exam-2026 b"); err != nil || code != "EXAM2026B" {
		t.Fatalf("set: %q, %v", code, err)
	}
	for _, bad := range []string{"", "short-7", "exam_2026", "ujian2026é", strings.Repeat("A", 33)} {
		if _, err := s.SetStopCode(ctx, bad); !errors.Is(err, ErrBadStopCode) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if code, _ := s.StopCode(ctx); code != "EXAM2026B" {
		t.Fatalf("code after rejected changes: %q", code)
	}
}
