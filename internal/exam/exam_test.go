package exam

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/icarrr/proctornode/internal/database"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/protocol"
)

func setup(t *testing.T) (*Store, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "exam.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	room, _ := device.NewStore(db).CreateRoom(context.Background(), "Room A")
	return New(db), room.ID
}

func TestLifecycle(t *testing.T) {
	s, room := setup(t)
	ctx := context.Background()

	if _, err := s.Create(ctx, " ", &room, Settings{}, "admin"); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := s.Create(ctx, "X", &room, Settings{Mode: "maybe"}, "admin"); err == nil {
		t.Fatal("bad mode accepted")
	}
	e, err := s.Create(ctx, "Math final", &room, Settings{Apps: []string{" chrome ", "Chrome", ""}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != Preparing || e.Settings.Mode != protocol.PolicyBlocklist || len(e.Settings.Apps) != 1 {
		t.Fatalf("created: %+v", e)
	}
	if p := e.Policy(); p.ExamID != 0 {
		t.Fatal("a preparing exam must not impose a policy")
	}

	if _, err := s.Transition(ctx, e.ID, Preparing, Running); !errors.Is(err, ErrBadTransition) {
		t.Fatalf("skip to running: %v", err)
	}
	e, _ = s.Transition(ctx, e.ID, Preparing, Ready)
	if p := e.Policy(); p.ExamID != e.ID || p.Active {
		t.Fatalf("ready policy: %+v", p)
	}
	if _, err := s.Update(ctx, e.ID, "renamed", &room, Settings{}); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("edit while ready: %v", err)
	}
	active, ok, _ := s.ActiveInRoom(ctx, room)
	if !ok || active.ID != e.ID {
		t.Fatal("ready exam should be active in its room")
	}
	if _, err := s.Delete(ctx, e.ID); err == nil {
		t.Fatal("deleted an active exam")
	}

	// Stale transition (someone else moved it) is refused.
	if _, err := s.Transition(ctx, e.ID, Preparing, Ready); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale: %v", err)
	}

	e, _ = s.Transition(ctx, e.ID, Ready, Running)
	if p := e.Policy(); !p.Active || e.StartedAt == nil {
		t.Fatalf("running: %+v", e)
	}
	e, _ = s.Transition(ctx, e.ID, Running, Finishing)
	e, _ = s.Transition(ctx, e.ID, Finishing, Completed)
	if e.EndedAt == nil || e.Policy().ExamID != 0 {
		t.Fatalf("completed: %+v", e)
	}
	if _, ok, _ := s.ActiveInRoom(ctx, room); ok {
		t.Fatal("completed exam still active")
	}
	if _, err := s.Delete(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
}

func TestAlerts(t *testing.T) {
	s, room := setup(t)
	ctx := context.Background()
	e, _ := s.Create(ctx, "Quiz", &room, Settings{}, "admin")
	a, err := s.AddAlert(ctx, e.ID, "dev_1", "PC-001", protocol.Violation{Kind: "blocked_app", Name: "chrome.exe", Detail: "pid 1"})
	if err != nil {
		t.Fatal(err)
	}
	list, _ := s.Alerts(ctx, e.ID, 0)
	if len(list) != 1 || list[0].Name != "chrome.exe" || list[0].AcknowledgedBy != "" {
		t.Fatalf("alerts: %+v", list)
	}
	acked, err := s.Acknowledge(ctx, a.ID, "admin")
	if err != nil || acked.AcknowledgedBy != "admin" || acked.AcknowledgedAt == nil {
		t.Fatalf("ack: %+v %v", acked, err)
	}
	if _, err := s.Acknowledge(ctx, a.ID, "op"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("double ack: %v", err)
	}
}
