package exam

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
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

	// Resume keeps the start time and clears the end.
	started := *e.StartedAt
	e, err = s.Transition(ctx, e.ID, Completed, Running)
	if err != nil || e.EndedAt != nil || *e.StartedAt != started {
		t.Fatalf("resumed: %+v %v", e, err)
	}
	if active, ok, _ := s.ActiveInRoom(ctx, room); !ok || active.ID != e.ID {
		t.Fatal("resumed exam should be active again")
	}
	s.Transition(ctx, e.ID, Running, Finishing)
	e, _ = s.Transition(ctx, e.ID, Finishing, Completed)
	if e.EndedAt == nil {
		t.Fatal("completed again without ended_at")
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

func TestUpdateRulesWhileActive(t *testing.T) {
	s, room := setup(t)
	ctx := context.Background()
	e, _ := s.Create(ctx, "Math", &room, Settings{Mode: protocol.PolicyAllowlist, URLs: []string{"exam.school.edu"},
		LockUntilRunning: true, FileIDs: []int64{7}}, "admin")
	if _, _, err := s.UpdateRules(ctx, e.ID, "Math", e.Settings); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("preparing goes through Update: %v", err)
	}
	s.Transition(ctx, e.ID, Preparing, Ready)
	s.Transition(ctx, e.ID, Ready, Running)

	before, after, err := s.UpdateRules(ctx, e.ID, " Math final ", Settings{
		Mode: protocol.PolicyAllowlist, Apps: []string{"calc.exe"}, URLs: []string{"exam.school.edu", "accounts.google.com"},
		LockUntilRunning: false, FileIDs: []int64{}, // ignored once active
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Settings.URLs) != 1 || after.Name != "Math final" || len(after.Settings.URLs) != 2 || after.Settings.Apps[0] != "calc.exe" {
		t.Fatalf("rules: %+v", after)
	}
	if !after.Settings.LockUntilRunning || len(after.Settings.FileIDs) != 1 || *after.RoomID != room {
		t.Fatalf("fixed fields changed: %+v", after)
	}
	if p := after.Policy(); !p.Active || len(p.URLs) != 2 {
		t.Fatalf("policy: %+v", p)
	}

	s.Transition(ctx, e.ID, Running, Finishing)
	s.Transition(ctx, e.ID, Finishing, Completed)
	if _, _, err := s.UpdateRules(ctx, e.ID, "x", after.Settings); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("completed: %v", err)
	}
}

func TestAllowItem(t *testing.T) {
	s, room := setup(t)
	ctx := context.Background()
	e, _ := s.Create(ctx, "Math", &room, Settings{Mode: protocol.PolicyAllowlist, URLs: []string{"exam.school.edu"}}, "admin")
	if _, err := s.AllowItem(ctx, e.ID, "unlisted_url", "wikipedia.org"); !errors.Is(err, ErrNotEditable) {
		t.Fatalf("preparing: %v", err)
	}
	s.Transition(ctx, e.ID, Preparing, Ready)
	s.Transition(ctx, e.ID, Ready, Running)

	got, err := s.AllowItem(ctx, e.ID, "unlisted_url", "wikipedia.org")
	if err != nil || len(got.Settings.URLs) != 2 {
		t.Fatalf("allow url: %+v %v", got.Settings, err)
	}
	got, _ = s.AllowItem(ctx, e.ID, "unlisted_url", "Wikipedia.org") // dedupe, case-insensitive
	if len(got.Settings.URLs) != 2 {
		t.Fatalf("duplicate added: %v", got.Settings.URLs)
	}
	if got, err = s.AllowItem(ctx, e.ID, "unlisted_app", "calc.exe"); err != nil || len(got.Settings.Apps) != 1 {
		t.Fatalf("allow app: %+v %v", got.Settings, err)
	}
	if _, err := s.AllowItem(ctx, e.ID, "blocked_url", "x.com"); err == nil {
		t.Fatal("blocked_url accepted")
	}

	// Revoke undoes a mistaken Allow, case-insensitively, and keeps the rest.
	if got, err = s.RevokeItem(ctx, e.ID, "unlisted_url", "WIKIPEDIA.org"); err != nil ||
		strings.Join(got.Settings.URLs, ",") != "exam.school.edu" {
		t.Fatalf("revoke url: %+v %v", got.Settings, err)
	}
	if got, err = s.RevokeItem(ctx, e.ID, "unlisted_app", "calc.exe"); err != nil || len(got.Settings.Apps) != 0 {
		t.Fatalf("revoke app: %+v %v", got.Settings, err)
	}
	if _, err := s.RevokeItem(ctx, e.ID, "blocked_url", "x.com"); err == nil {
		t.Fatal("revoke blocked_url accepted")
	}

	b, _ := s.Create(ctx, "Block", &room, Settings{Mode: protocol.PolicyBlocklist}, "admin")
	if _, err := s.AllowItem(ctx, b.ID, "unlisted_url", "x.com"); !errors.Is(err, ErrNotEditable) && !errors.Is(err, ErrNotAllowList) {
		t.Fatalf("blocklist: %v", err)
	}
}

func TestOpenAlertsAndAcknowledgeMatching(t *testing.T) {
	s, room := setup(t)
	ctx := context.Background()
	e, _ := s.Create(ctx, "Essay", &room, Settings{Mode: protocol.PolicyAllowlist}, "admin")
	s.Transition(ctx, e.ID, Preparing, Ready)
	s.Transition(ctx, e.ID, Ready, Running)
	add := func(dev, kind, name string) {
		s.AddAlert(ctx, e.ID, dev, dev, protocol.Violation{ExamID: e.ID, Kind: kind, Name: name})
	}
	add("pc-1", "unlisted_url", "wikipedia.org")
	add("pc-2", "unlisted_url", "wikipedia.org")
	add("pc-3", "unlisted_url", "youtube.com")
	add("pc-1", "unlisted_app", "wikipedia.org") // same name, other kind: not matched

	open, err := s.OpenAlerts(ctx, 0)
	if err != nil || len(open) != 4 || open[0].ExamName != "Essay" || open[0].ExamMode != protocol.PolicyAllowlist {
		t.Fatalf("open: %+v %v", open, err)
	}
	acked, err := s.AcknowledgeMatching(ctx, e.ID, "unlisted_url", "wikipedia.org", "budi")
	if err != nil || len(acked) != 2 || acked[0].AcknowledgedBy != "budi" {
		t.Fatalf("acked: %+v %v", acked, err)
	}
	if open, _ = s.OpenAlerts(ctx, 0); len(open) != 2 {
		t.Fatalf("after ack: %+v", open)
	}

	// Finished exams drop out of the alert center.
	s.Transition(ctx, e.ID, Running, Finishing)
	if open, _ = s.OpenAlerts(ctx, 0); len(open) != 0 {
		t.Fatalf("finishing exam still listed: %+v", open)
	}
}
