package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/protocol"
)

func policyIs(examID int64, active bool) func(protocol.Command) bool {
	return func(c protocol.Command) bool {
		var p protocol.Policy
		return c.Action == protocol.ActionPolicySet && json.Unmarshal(c.Params, &p) == nil && p.ExamID == examID && p.Active == active
	}
}

func lockIs(locked bool) func(protocol.Command) bool {
	return func(c protocol.Command) bool {
		var p protocol.LockParams
		return c.Action == protocol.ActionLockSet && json.Unmarshal(c.Params, &p) == nil && p.Locked == locked
	}
}

func TestExamLifecycleEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room A")
	caps := protocol.Capabilities{Lock: true, Processes: true, FileTransfer: true}
	reply := func(c protocol.Command) *protocol.Result {
		r := protocol.ResultOK(nil)
		if c.Action == protocol.ActionLockSet {
			r = protocol.ResultOK(protocol.LockResult{Applied: true})
		}
		return &r
	}
	pc1 := h.connectAgent(t, "pc-1", caps, true, reply)
	h.srv.Devices.Update(ctx, pc1.id, "PC-001", &room.ID, true)
	pc2ID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-2", Hostname: "pc-2"})
	h.srv.Devices.Update(ctx, pc2ID, "PC-002", &room.ID, true)
	f := h.upload(t, "paper.pdf", "questions")

	var e exam.Exam
	code := h.do("POST", "/api/exams", map[string]any{
		"name": "Math final", "room_id": room.ID,
		"settings": map[string]any{"apps": []string{"chrome"}, "lock_until_running": true, "lock_on_finish": true, "file_ids": []int64{f.ID}},
	}, &e)
	if code != http.StatusCreated || e.Status != exam.Preparing {
		t.Fatalf("create: %d %+v", code, e)
	}
	transition := func(to string) []string {
		t.Helper()
		var out struct {
			Exam  exam.Exam
			Notes []string
		}
		if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, &out); code != 200 {
			t.Fatalf("transition to %s: %d", to, code)
		}
		e = out.Exam
		return out.Notes
	}

	// Ready: policy (inactive), files and lock go to the room.
	notes := transition(exam.Ready)
	pc1.all(t, isAction(protocol.ActionFileFetch), lockIs(true), policyIs(e.ID, false))
	if got, _ := h.srv.Exams.Get(ctx, e.ID); len(got.TransferIDs) != 1 {
		t.Fatalf("exam transfers: %+v", got.TransferIDs)
	}
	if d, _ := h.srv.Devices.Get(ctx, pc2ID); !d.LockDesired {
		t.Fatal("offline device should have the lock queued")
	}
	if !strings.Contains(strings.Join(notes, ";"), "locked 1 devices (1 queued)") {
		t.Errorf("notes: %v", notes)
	}

	// Only one active exam per room.
	var other exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Other", "room_id": room.ID}, &other)
	if code := h.do("POST", "/api/exams/"+itoa(other.ID)+"/transition", map[string]string{"to": "ready"}, nil); code != http.StatusConflict {
		t.Fatalf("second active exam: %d", code)
	}
	if code := h.do("PATCH", "/api/exams/"+itoa(e.ID), map[string]any{"name": "x", "room_id": room.ID}, nil); code != http.StatusConflict {
		t.Fatalf("edit while ready: %d", code)
	}

	// Readiness: pc1 has confirmed the policy, pc2 is offline.
	var ready []Readiness
	h.do("GET", "/api/exams/"+itoa(e.ID)+"/readiness", nil, &ready)
	byName := map[string]Readiness{}
	for _, r := range ready {
		byName[r.Name] = r
	}
	if !byName["PC-001"].PolicyOK || byName["PC-001"].FilesTotal != 1 || byName["PC-002"].Online || byName["PC-002"].Ready {
		t.Fatalf("readiness: %+v", ready)
	}

	// Running: unlock and activate the policy.
	transition(exam.Running)
	pc1.all(t, lockIs(false), policyIs(e.ID, true))

	// A violation becomes an alert; one for another exam is ignored.
	pc1.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventPolicyViolation,
		protocol.Violation{ExamID: e.ID, Kind: "blocked_app", Name: "chrome.exe", Detail: "pid 42"}))
	pc1.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventPolicyViolation,
		protocol.Violation{ExamID: other.ID, Kind: "blocked_app", Name: "discord.exe"}))
	var alerts []exam.Alert
	waitUntil(t, "alert", func() bool {
		h.do("GET", "/api/exams/"+itoa(e.ID)+"/alerts", nil, &alerts)
		return len(alerts) == 1
	})
	if alerts[0].DeviceName != "PC-001" || alerts[0].Name != "chrome.exe" {
		t.Fatalf("alert: %+v", alerts[0])
	}
	if others, _ := h.srv.Exams.Alerts(ctx, other.ID, 0); len(others) != 0 {
		t.Fatal("alert stored for an exam that is not running")
	}
	var acked exam.Alert
	if code := h.do("POST", "/api/alerts/"+itoa(alerts[0].ID)+"/ack", nil, &acked); code != 200 || acked.AcknowledgedBy != "admin" {
		t.Fatalf("ack: %d %+v", code, acked)
	}

	// Finishing locks again; Completed clears the policy and unlocks.
	transition(exam.Finishing)
	pc1.next(t, lockIs(true))
	transition(exam.Completed)
	pc1.all(t, lockIs(false), policyIs(0, false))

	// The offline device converges when it connects: unlocked, no policy.
	pc2 := h.connectAgent(t, "pc-2", caps, true, reply)
	pc2.all(t, lockIs(false), policyIs(0, false))

	for _, a := range []string{"EXAM_CREATED", "EXAM_READY", "EXAM_RUNNING", "EXAM_FINISHING", "EXAM_COMPLETED", audit.ActionAlertAck} {
		if list, _ := h.srv.Audit.List(ctx, audit.Filter{Action: a}); len(list) == 0 {
			t.Errorf("audit missing %s", a)
		}
	}
}
