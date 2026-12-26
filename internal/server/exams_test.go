package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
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
	// Editing a Ready exam changes only name and rules; the room stays.
	var edited exam.Exam
	if code := h.do("PATCH", "/api/exams/"+itoa(e.ID), map[string]any{"name": "Math final", "room_id": other.ID,
		"settings": map[string]any{"apps": []string{"chrome"}}}, &edited); code != 200 || *edited.RoomID != room.ID {
		t.Fatalf("edit while ready: %d %+v", code, edited)
	}
	pc1.next(t, policyIs(e.ID, false))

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

	// Resume is refused while another exam holds the room, then reactivates the policy.
	h.do("POST", "/api/exams/"+itoa(other.ID)+"/transition", map[string]string{"to": "ready"}, nil)
	if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": "running"}, nil); code != http.StatusConflict {
		t.Fatalf("resume over an active exam: %d", code)
	}
	h.do("POST", "/api/exams/"+itoa(other.ID)+"/transition", map[string]string{"to": "preparing"}, nil)
	startedAt := *e.StartedAt
	if notes := transition(exam.Running); notes[0] != "resumed" || e.EndedAt != nil || *e.StartedAt != startedAt {
		t.Fatalf("resume: %v %+v", notes, e)
	}
	for _, pc := range []*fakeAgent{pc1, pc2} {
		pc.all(t, lockIs(false), policyIs(e.ID, true))
	}
	resumedAudit := false
	runs, _ := h.srv.Audit.List(ctx, audit.Filter{Action: "EXAM_RUNNING"})
	for _, en := range runs {
		resumedAudit = resumedAudit || strings.HasPrefix(en.Detail, "resumed")
	}
	if len(runs) != 2 || !resumedAudit {
		t.Fatalf("EXAM_RUNNING audit: %+v", runs)
	}
	// A device joining after the resume gets the room's active policy and stays unlocked.
	pc3ID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-3", Hostname: "pc-3"})
	h.srv.Devices.Update(ctx, pc3ID, "PC-003", &room.ID, true)
	pc3 := h.connectAgent(t, "pc-3", caps, true, reply)
	pc3.all(t, lockIs(false), policyIs(e.ID, true))

	for _, a := range []string{"EXAM_CREATED", "EXAM_READY", "EXAM_RUNNING", "EXAM_FINISHING", "EXAM_COMPLETED", audit.ActionAlertAck} {
		if list, _ := h.srv.Audit.List(ctx, audit.Filter{Action: a}); len(list) == 0 {
			t.Errorf("audit missing %s", a)
		}
	}
}

// A PC that is already connected gets the room's rules when it is approved into
// the room, and loses them when it is moved out.
func TestApproveAndMovePushExamPolicy(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room A")
	other, _ := h.srv.Devices.CreateRoom(ctx, "Room B")
	var e exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Quiz", "room_id": room.ID, "settings": map[string]any{"mode": "allowlist"}}, &e)
	for _, to := range []string{exam.Ready, exam.Running} {
		if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil); code != 200 {
			t.Fatalf("transition to %s: %d", to, code)
		}
	}

	pc := h.connectAgent(t, "pc-1", protocol.Capabilities{}, false, okReply)
	if code := h.do("POST", "/api/devices/"+pc.id+"/approve", map[string]any{"name": "PC-1", "room_id": room.ID}, nil); code != 200 {
		t.Fatalf("approve: %d", code)
	}
	pc.all(t, policyIs(e.ID, true))
	if code := h.do("PATCH", "/api/devices/"+pc.id, map[string]any{"name": "PC-1", "room_id": other.ID}, nil); code != 200 {
		t.Fatalf("move: %d", code)
	}
	pc.all(t, policyIs(0, false))
}

func TestEditRunningExamPushesRulesAndAllowFromAlert(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room B")
	cb := h.connectAgent(t, "cb-1", protocol.Capabilities{Processes: true}, true, okReply)
	h.srv.Devices.Update(ctx, cb.id, "CB-01", &room.ID, true)

	var e exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Essay", "room_id": room.ID,
		"settings": map[string]any{"mode": "allowlist", "urls": []string{"exam.school.edu"}}}, &e)
	for _, to := range []string{exam.Ready, exam.Running} {
		if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil); code != 200 {
			t.Fatalf("to %s: %d", to, code)
		}
	}
	cb.next(t, policyIs(e.ID, true))
	urlsAre := func(want ...string) func(protocol.Command) bool {
		return func(c protocol.Command) bool {
			var p protocol.Policy
			return c.Action == protocol.ActionPolicySet && json.Unmarshal(c.Params, &p) == nil && p.Active &&
				strings.Join(p.URLs, ",") == strings.Join(want, ",")
		}
	}

	// Edit the running exam: the new website list reaches the room at once.
	if code := h.do("PATCH", "/api/exams/"+itoa(e.ID), map[string]any{"name": "Essay",
		"settings": map[string]any{"mode": "allowlist", "urls": []string{"exam.school.edu", "accounts.google.com"}}}, nil); code != 200 {
		t.Fatalf("edit running: %d", code)
	}
	cb.next(t, urlsAre("exam.school.edu", "accounts.google.com"))

	// Allow from an alert: appended, pushed, and every matching alert acknowledged.
	cb2 := h.connectAgent(t, "cb-2", protocol.Capabilities{Processes: true}, true, okReply)
	h.srv.Devices.Update(ctx, cb2.id, "CB-02", &room.ID, true)
	for _, agent := range []*fakeAgent{cb, cb2} {
		agent.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventPolicyViolation,
			protocol.Violation{ExamID: e.ID, Kind: "unlisted_url", Name: "wikipedia.org"}))
	}
	var alerts []exam.Alert
	waitUntil(t, "alerts", func() bool {
		h.do("GET", "/api/alerts/open", nil, &alerts)
		return len(alerts) == 2
	})
	if alerts[0].ExamName != "Essay" || alerts[0].ExamMode != "allowlist" {
		t.Fatalf("open alert lacks exam info: %+v", alerts[0])
	}
	alerts0 := alerts[0].ID
	if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/allow", map[string]any{"alert_id": alerts0}, nil); code != 200 {
		t.Fatalf("allow: %d", code)
	}
	cb.next(t, urlsAre("exam.school.edu", "accounts.google.com", "wikipedia.org"))
	h.do("GET", "/api/alerts/open", nil, &alerts)
	if len(alerts) != 0 {
		t.Fatalf("matching alerts still open: %+v", alerts)
	}

	// Undo the Allow: the site leaves the list and the room is told at once.
	if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/revoke", map[string]any{"alert_id": alerts0}, nil); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	cb.next(t, urlsAre("exam.school.edu", "accounts.google.com"))
	if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/revoke", map[string]any{"alert_id": 9999}, nil); code != http.StatusNotFound {
		t.Fatalf("revoke unknown alert: %d", code)
	}

	// Acknowledge with all_matching clears a whole group in one call.
	for _, agent := range []*fakeAgent{cb, cb2} {
		agent.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventPolicyViolation,
			protocol.Violation{ExamID: e.ID, Kind: "unlisted_url", Name: "games.io"}))
	}
	waitUntil(t, "games alerts", func() bool {
		h.do("GET", "/api/alerts/open", nil, &alerts)
		return len(alerts) == 2
	})
	if code := h.do("POST", "/api/alerts/"+itoa(alerts[0].ID)+"/ack", map[string]bool{"all_matching": true}, nil); code != 200 {
		t.Fatalf("ack all: %d", code)
	}
	if h.do("GET", "/api/alerts/open", nil, &alerts); len(alerts) != 0 {
		t.Fatalf("group not cleared: %+v", alerts)
	}
	if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/allow", map[string]any{"alert_id": 9999}, nil); code != http.StatusNotFound {
		t.Fatalf("unknown alert: %d", code)
	}
	entries, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionExamUpdated})
	if len(entries) != 3 || !strings.Contains(entries[2].Detail, "websites +accounts.google.com") ||
		!strings.Contains(entries[1].Detail, "allowed website wikipedia.org") ||
		!strings.Contains(entries[0].Detail, "blocked website wikipedia.org again") {
		t.Fatalf("audit: %+v", entries)
	}

	// Completed exams are read-only.
	for _, to := range []string{exam.Finishing, exam.Completed} {
		h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil)
	}
	if code := h.do("PATCH", "/api/exams/"+itoa(e.ID), map[string]any{"name": "x"}, nil); code != http.StatusConflict {
		t.Fatalf("edit completed: %d", code)
	}
}

func TestExamReportCSV(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	var e exam.Exam
	h.login()
	if code := h.do("POST", "/api/exams", map[string]any{"name": "Math Final"}, &e); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	if _, err := h.srv.Exams.AddAlert(ctx, e.ID, "dev-1", "PC-023",
		protocol.Violation{Kind: "unlisted_app", Name: "discord.exe", Detail: "=cmd|calc"}); err != nil {
		t.Fatal(err)
	}

	resp, err := h.c.Get(h.ts.URL + "/api/exams/" + itoa(e.ID) + "/report.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/csv") ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), `exam-`+itoa(e.ID)+`-math-final.csv`) {
		t.Fatalf("response: %d %v", resp.StatusCode, resp.Header)
	}
	b, _ := io.ReadAll(resp.Body)
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 || recs[0][0] != "time" {
		t.Fatalf("rows: %q", recs)
	}
	// Oldest first: the creation audit entry, then the alert with its formula defused.
	if recs[1][1] != "audit" || recs[1][3] != audit.ActionExamCreated || recs[1][5] != "admin" {
		t.Errorf("audit row: %q", recs[1])
	}
	if recs[2][1] != "alert" || recs[2][2] != "PC-023" || recs[2][3] != "unlisted_app: discord.exe" || recs[2][4] != "'=cmd|calc" {
		t.Errorf("alert row: %q", recs[2])
	}

	// Signed out: refused.
	h.do("POST", "/api/logout", nil, nil)
	if code := h.do("GET", "/api/exams/"+itoa(e.ID)+"/report.csv", nil, nil); code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", code)
	}
}

func TestExamReportCoversResumedRuns(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room R")
	var e exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Physics", "room_id": room.ID}, &e)
	run := func(alert string, steps ...string) {
		t.Helper()
		for _, to := range steps {
			if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil); code != 200 {
				t.Fatalf("to %s: %d", to, code)
			}
			if to == exam.Running {
				if _, err := h.srv.Exams.AddAlert(ctx, e.ID, "dev-1", "PC-001", protocol.Violation{Kind: "blocked_app", Name: alert}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	run("first.exe", exam.Ready, exam.Running, exam.Finishing, exam.Completed)
	run("second.exe", exam.Running, exam.Finishing, exam.Completed)

	resp, err := h.c.Get(h.ts.URL + "/api/exams/" + itoa(e.ID) + "/report.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\uFEFF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, r := range recs[1:] {
		count[r[3]]++
		if r[3] == "EXAM_RUNNING" && strings.HasPrefix(r[4], "resumed") {
			count["resumed"]++
		}
	}
	if count["EXAM_RUNNING"] != 2 || count["resumed"] != 1 || count["EXAM_COMPLETED"] != 2 ||
		count["blocked_app: first.exe"] != 1 || count["blocked_app: second.exe"] != 1 {
		t.Fatalf("report rows %v: %q", count, recs)
	}
}

// reportAudit returns the audit rows of an exam's report.csv.
func (h *harness) reportAudit(t *testing.T, id int64) [][]string {
	t.Helper()
	resp, err := h.c.Get(h.ts.URL + "/api/exams/" + itoa(id) + "/report.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\uFEFF"))).ReadAll()
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("report: %d %v", resp.StatusCode, err)
	}
	var out [][]string
	for _, r := range recs[1:] {
		if r[1] == "audit" {
			out = append(out, r)
		}
	}
	return out
}

func TestExamReportKeepsRowsAcrossRename(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room R")
	var e, other exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Biology", "room_id": room.ID,
		"settings": map[string]any{"lock_until_running": true}}, &e)
	// "Bio" is a prefix of both names: the old name match mixed these exams' rows.
	h.do("POST", "/api/exams", map[string]any{"name": "Bio"}, &other)
	h.do("PATCH", "/api/exams/"+itoa(other.ID), map[string]any{"name": "Bio"}, nil)
	pc := h.connectAgent(t, "m-x", protocol.Capabilities{Lock: true}, true, func(c protocol.Command) *protocol.Result {
		r := protocol.ResultOK(protocol.LockResult{Applied: true})
		return &r
	})
	h.srv.Devices.Update(ctx, pc.id, "PC-007", &room.ID, true) // not via the API: its UPDATE_DEVICE row would match "Bio" by name

	step := func(to string) {
		t.Helper()
		if code := h.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil); code != 200 {
			t.Fatalf("to %s: %d", to, code)
		}
	}
	step(exam.Ready)
	step(exam.Running)
	if code := h.do("PATCH", "/api/exams/"+itoa(e.ID), map[string]any{"name": "Biology Final", "settings": e.Settings}, nil); code != 200 {
		t.Fatalf("rename while running: %d", code)
	}
	for _, to := range []string{exam.Finishing, exam.Completed, exam.Running, exam.Finishing, exam.Completed} {
		step(to)
	}

	want, err := h.srv.Audit.List(ctx, audit.Filter{ExamID: e.ID, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	rows := h.reportAudit(t, e.ID)
	got := map[string]int{}
	for _, r := range rows {
		got[r[3]]++
		if r[2] == "Bio" {
			t.Errorf("row of the other exam: %q", r)
		}
	}
	if len(rows) != len(want) || got[audit.ActionExamCreated] != 1 || rows[0][2] != "Biology" ||
		got["EXAM_RUNNING"] != 2 || got["EXAM_COMPLETED"] != 2 || got[audit.ActionExamUpdated] != 1 ||
		got[audit.ActionLockDevice] != 1 || got[audit.ActionUnlockDevice] == 0 {
		t.Fatalf("report has %d audit rows %v, want %d: %q", len(rows), got, len(want), rows)
	}
	for _, r := range h.reportAudit(t, other.ID) {
		if r[2] != "Bio" {
			t.Errorf("other exam's report has %q", r)
		}
	}
}

func TestExamReportListsLegacyRowsByName(t *testing.T) {
	h := newHarness(t)
	h.login()
	var e exam.Exam
	h.do("POST", "/api/exams", map[string]any{"name": "Chemistry"}, &e)
	// Rows written before migration 0010 have no exam_id.
	for _, q := range []string{
		"INSERT INTO audit_log(created_at, actor, action, target, detail, result) VALUES (1, 'admin', 'EXAM_RUNNING', 'Chemistry', '', 'SUCCESS')",
		"INSERT INTO audit_log(created_at, actor, action, target, detail, result) VALUES (2, 'admin', 'LOCK_DEVICE', 'PC-1', 'exam: Chemistry (ok)', 'SUCCESS')",
		"INSERT INTO audit_log(created_at, actor, action, target, detail, result) VALUES (3, 'admin', 'EXAM_RUNNING', 'Physics', '', 'SUCCESS')",
	} {
		if _, err := h.srv.Audit.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rows := h.reportAudit(t, e.ID)
	if len(rows) != 3 || rows[0][2] != "Chemistry" || rows[1][4] != "exam: Chemistry (ok)" || rows[2][3] != audit.ActionExamCreated {
		t.Fatalf("rows: %q", rows)
	}
}

func TestCSVSafe(t *testing.T) {
	for in, want := range map[string]string{"=1+1": "'=1+1", "+x": "'+x", "-x": "'-x", "@x": "'@x", "chrome": "chrome", "": ""} {
		if got := csvSafe(in); got != want {
			t.Errorf("csvSafe(%q) = %q", in, got)
		}
	}
}
