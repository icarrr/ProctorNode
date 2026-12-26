package server

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/policy"
	"github.com/icarrr/proctornode/internal/protocol"
)

// maxClockSkewMs is the readiness limit for agent clock drift.
const maxClockSkewMs = 5000

// policyAcks remembers the policy each device last confirmed, for readiness.
type policyAcks struct {
	mu sync.Mutex
	m  map[string]protocol.Policy
}

func (p *policyAcks) set(id string, pol protocol.Policy) {
	p.mu.Lock()
	if p.m == nil {
		p.m = map[string]protocol.Policy{}
	}
	p.m[id] = pol
	p.mu.Unlock()
}

func (p *policyAcks) get(id string) (protocol.Policy, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pol, ok := p.m[id]
	return pol, ok
}

func (s *Server) examError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, exam.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, exam.ErrBadTransition), errors.Is(err, exam.ErrNotEditable), errors.Is(err, exam.ErrConflict),
		errors.Is(err, exam.ErrNotAllowList):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusBadRequest, err.Error())
	}
}

type examRequest struct {
	Name     string        `json:"name"`
	RoomID   *int64        `json:"room_id"`
	Settings exam.Settings `json:"settings"`
}

func (s *Server) handleListExams(w http.ResponseWriter, r *http.Request) {
	list, err := s.Exams.List(r.Context())
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleExamDefaults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"blocklist": policy.DefaultBlocklist})
}

func (s *Server) handleCreateExam(w http.ResponseWriter, r *http.Request) {
	var req examRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	user := userFrom(r.Context()).Username
	e, err := s.Exams.Create(r.Context(), req.Name, req.RoomID, req.Settings, user)
	if err != nil {
		s.examError(w, err)
		return
	}
	s.Audit.RecordExam(r.Context(), e.ID, user, audit.ActionExamCreated, e.Name, "", "")
	s.browsers.broadcast("exams.changed", nil)
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) handleGetExam(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	e, err := s.Exams.Get(r.Context(), id)
	if err != nil {
		s.examError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// handleUpdateExam edits an exam. In Preparing everything can change. Once
// active (Ready, Running, Finishing) only the name and the rules (mode, apps,
// websites) can, and the new policy goes to the room at once, so a forgotten
// site or app can be allowed without stopping the exam.
func (s *Server) handleUpdateExam(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	var req examRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	user := userFrom(ctx).Username
	cur, err := s.Exams.Get(ctx, id)
	if err != nil {
		s.examError(w, err)
		return
	}
	if !exam.IsActive(cur.Status) {
		e, err := s.Exams.Update(ctx, id, req.Name, req.RoomID, req.Settings)
		if err != nil {
			s.examError(w, err)
			return
		}
		s.Audit.RecordExam(ctx, e.ID, user, audit.ActionExamUpdated, e.Name, "", "")
		s.browsers.broadcast("exams.changed", nil)
		writeJSON(w, http.StatusOK, e)
		return
	}

	before, e, err := s.Exams.UpdateRules(ctx, id, req.Name, req.Settings)
	if err != nil {
		s.examError(w, err)
		return
	}
	pushed := s.pushPolicy(ctx, s.roomDevices(ctx, e.RoomID), e.Policy())
	detail := fmt.Sprintf("rules changed while %s: %s; policy sent to %d online devices", e.Status, rulesDiff(before.Settings, e.Settings), pushed)
	s.Audit.RecordExam(ctx, e.ID, user, audit.ActionExamUpdated, e.Name, detail, "")
	s.browsers.broadcast("exams.changed", nil)
	writeJSON(w, http.StatusOK, e)
}

// handleAllowFromAlert adds what an alert reported (an unlisted app or
// website) to the running allow-list exam, pushes the policy, and
// acknowledges the alert.
func (s *Server) handleAllowFromAlert(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	var req struct {
		AlertID int64 `json:"alert_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	user := userFrom(ctx).Username
	a, err := s.Exams.Alert(ctx, req.AlertID)
	if err != nil || a.ExamID != id {
		writeError(w, http.StatusNotFound, "alert not found in this exam")
		return
	}
	e, err := s.Exams.AllowItem(ctx, id, a.Kind, a.Name)
	if err != nil {
		s.examError(w, err)
		return
	}
	pushed := s.pushPolicy(ctx, s.roomDevices(ctx, e.RoomID), e.Policy())
	what := "website"
	if a.Kind == "unlisted_app" {
		what = "app"
	}
	s.Audit.RecordExam(ctx, e.ID, user, audit.ActionExamUpdated, e.Name,
		fmt.Sprintf("allowed %s %s from an alert on %s; policy sent to %d online devices", what, a.Name, a.DeviceName, pushed), "")
	// The decision covers every device that hit the same app or site.
	acked, _ := s.Exams.AcknowledgeMatching(ctx, id, a.Kind, a.Name, user)
	for _, x := range acked {
		s.browsers.broadcast("alert.updated", x)
	}
	s.browsers.broadcast("exams.changed", nil)
	writeJSON(w, http.StatusOK, e)
}

// handleRevokeFromAlert undoes handleAllowFromAlert: it removes the app or
// website the alert reported from the running allow-list exam and pushes the
// policy, so a mistaken Allow can be taken back without stopping the exam.
// Acknowledged alerts stay acknowledged; new attempts raise new alerts.
func (s *Server) handleRevokeFromAlert(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	var req struct {
		AlertID int64 `json:"alert_id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	user := userFrom(ctx).Username
	a, err := s.Exams.Alert(ctx, req.AlertID)
	if err != nil || a.ExamID != id {
		writeError(w, http.StatusNotFound, "alert not found in this exam")
		return
	}
	e, err := s.Exams.RevokeItem(ctx, id, a.Kind, a.Name)
	if err != nil {
		s.examError(w, err)
		return
	}
	pushed := s.pushPolicy(ctx, s.roomDevices(ctx, e.RoomID), e.Policy())
	what := "website"
	if a.Kind == "unlisted_app" {
		what = "app"
	}
	s.Audit.RecordExam(ctx, e.ID, user, audit.ActionExamUpdated, e.Name,
		fmt.Sprintf("blocked %s %s again (undid Allow); policy sent to %d online devices", what, a.Name, pushed), "")
	s.browsers.broadcast("exams.changed", nil)
	writeJSON(w, http.StatusOK, e)
}

// rulesDiff describes rule changes for the audit log, e.g.
// "websites +accounts.google.com -x.com".
func rulesDiff(a, b exam.Settings) string {
	var parts []string
	if a.Mode != b.Mode {
		parts = append(parts, "mode "+a.Mode+" → "+b.Mode)
	}
	list := func(label string, old, cur []string) {
		in := func(list []string, v string) bool {
			for _, x := range list {
				if strings.EqualFold(x, v) {
					return true
				}
			}
			return false
		}
		var d []string
		for _, v := range cur {
			if !in(old, v) {
				d = append(d, "+"+v)
			}
		}
		for _, v := range old {
			if !in(cur, v) {
				d = append(d, "-"+v)
			}
		}
		if len(d) > 0 {
			parts = append(parts, label+" "+strings.Join(d, " "))
		}
	}
	list("apps", a.Apps, b.Apps)
	list("websites", a.URLs, b.URLs)
	if len(parts) == 0 {
		return "no rule changes"
	}
	return strings.Join(parts, "; ")
}

func (s *Server) handleDeleteExam(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	e, err := s.Exams.Delete(r.Context(), id)
	if err != nil {
		s.examError(w, err)
		return
	}
	s.Audit.RecordExam(r.Context(), e.ID, userFrom(r.Context()).Username, audit.ActionExamDeleted, e.Name, "", "")
	s.browsers.broadcast("exams.changed", nil)
	w.WriteHeader(http.StatusNoContent)
}

// handleExamTransition moves an exam through its lifecycle and applies the
// side effects to the room's devices.
func (s *Server) handleExamTransition(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	var req struct {
		To string `json:"to"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	e, err := s.Exams.Get(ctx, id)
	if err != nil {
		s.examError(w, err)
		return
	}
	if !exam.CanTransition(e.Status, req.To) {
		writeError(w, http.StatusConflict, fmt.Sprintf("cannot go from %s to %s", e.Status, req.To))
		return
	}
	resumed := e.Status == exam.Completed && req.To == exam.Running
	if req.To == exam.Ready || resumed {
		if e.RoomID == nil {
			writeError(w, http.StatusConflict, "choose a room before getting ready")
			return
		}
		if other, ok, err := s.Exams.ActiveInRoom(ctx, *e.RoomID); err == nil && ok && other.ID != e.ID {
			writeError(w, http.StatusConflict, fmt.Sprintf("room already has an active exam: %s", other.Name))
			return
		}
	}

	user := userFrom(ctx).Username
	e, err = s.Exams.Transition(ctx, id, e.Status, req.To)
	if err != nil {
		s.examError(w, err)
		return
	}
	notes := s.applyExamState(ctx, e, user)
	if resumed {
		notes = append([]string{"resumed"}, notes...)
	}
	s.Audit.RecordExam(ctx, e.ID, user, audit.ExamAction(req.To), e.Name, strings.Join(notes, "; "), "")
	s.browsers.broadcast("exams.changed", nil)
	writeJSON(w, http.StatusOK, map[string]any{"exam": e, "notes": notes})
}

// roomDevices returns approved devices in the exam's room.
func (s *Server) roomDevices(ctx context.Context, roomID *int64) []device.Device {
	if roomID == nil {
		return nil
	}
	all, err := s.Devices.List(ctx)
	if err != nil {
		return nil
	}
	var out []device.Device
	for _, d := range all {
		if d.Approved && d.RoomID != nil && *d.RoomID == *roomID {
			out = append(out, d)
		}
	}
	return out
}

// applyExamState performs a transition's side effects and returns
// human-readable notes for the operator and the audit log.
func (s *Server) applyExamState(ctx context.Context, e exam.Exam, user string) []string {
	devices := s.roomDevices(ctx, e.RoomID)
	var notes []string
	lockAll := func(locked bool, msg string) {
		var countMu sync.Mutex
		counts := map[string]int{}
		forEach(devices, bulkConcurrency, func(d device.Device) {
			res := s.setLock(ctx, d, locked, msg)
			s.Audit.RecordExam(ctx, e.ID, user, map[bool]string{true: audit.ActionLockDevice, false: audit.ActionUnlockDevice}[locked],
				d.Name, "exam: "+e.Name+" ("+res.Status+")", "")
			countMu.Lock()
			counts[res.Status]++
			countMu.Unlock()
		})
		verb := map[bool]string{true: "locked", false: "unlocked"}[locked]
		notes = append(notes, fmt.Sprintf("%s %d devices (%d queued)", verb, counts[StatusOK], counts[StatusQueued]))
	}

	switch e.Status {
	case exam.Ready:
		if n := len(e.Settings.FileIDs); n > 0 {
			var ids []string
			for _, d := range devices {
				ids = append(ids, d.ID)
			}
			var transfers []int64
			for _, fid := range e.Settings.FileIDs {
				t, err := s.Files.CreateTransfer(ctx, fid, ids, "", user)
				if err != nil {
					notes = append(notes, fmt.Sprintf("file %d not sent: %v", fid, err))
					continue
				}
				transfers = append(transfers, t.ID)
				for _, id := range ids {
					s.dispatchFetch(id, t.ID)
				}
				s.Audit.RecordExam(ctx, e.ID, user, audit.ActionSendFile, t.File.Name, fmt.Sprintf("exam: %s, %d devices", e.Name, len(ids)), "")
			}
			s.Exams.SetTransfers(ctx, e.ID, transfers)
			s.browsers.broadcast("transfers.changed", nil)
			notes = append(notes, fmt.Sprintf("sending %d file(s) to %d devices", len(transfers), len(ids)))
		}
		if e.Settings.LockUntilRunning {
			lockAll(true, fmt.Sprintf("The exam \"%s\" will start soon. Please wait.", e.Name))
		}
	case exam.Running:
		if e.Settings.LockUntilRunning {
			lockAll(false, "")
		}
	case exam.Finishing:
		if e.Settings.LockOnFinish {
			lockAll(true, "The exam has finished. Please wait.")
		}
	case exam.Completed, exam.Preparing:
		if e.Settings.LockOnFinish || e.Settings.LockUntilRunning {
			lockAll(false, "")
		}
	}
	pushed := s.pushPolicy(ctx, devices, e.Policy())
	notes = append(notes, fmt.Sprintf("policy sent to %d online devices", pushed))
	return notes
}

// pushPolicy sends a policy to the online devices; offline ones get it when
// they connect (pushExamPolicy). Returns how many confirmed.
func (s *Server) pushPolicy(ctx context.Context, devices []device.Device, pol protocol.Policy) int {
	var mu sync.Mutex
	n := 0
	forEach(devices, bulkConcurrency, func(d device.Device) {
		if !s.Registry.IsOnline(d.ID) {
			return
		}
		res, err := s.agents.request(ctx, d.ID, protocol.ActionPolicySet, pol, commandTimeout)
		if err == nil && res.OK {
			s.policies.set(d.ID, pol)
			mu.Lock()
			n++
			mu.Unlock()
		}
	})
	return n
}

// pushExamPolicy sends the room's current exam policy (or an empty one) to a
// device that just connected, was approved or changed rooms, so it never keeps
// a stale policy.
func (s *Server) pushExamPolicy(d device.Device) {
	go func() {
		ctx := contextBG()
		pol := protocol.Policy{}
		if d.RoomID != nil {
			if e, ok, err := s.Exams.ActiveInRoom(ctx, *d.RoomID); err == nil && ok {
				pol = e.Policy()
			}
		}
		if res, err := s.agents.request(ctx, d.ID, protocol.ActionPolicySet, pol, commandTimeout); err == nil && res.OK {
			s.policies.set(d.ID, pol)
		}
	}()
}

// handlePolicyViolation turns an agent's report into an alert, if the exam
// is still running in the device's room.
func (s *Server) handlePolicyViolation(deviceID string, v protocol.Violation) {
	ctx := contextBG()
	e, err := s.Exams.Get(ctx, v.ExamID)
	if err != nil || e.Status != exam.Running {
		return
	}
	d, err := s.Devices.Get(ctx, deviceID)
	if err != nil || d.RoomID == nil || e.RoomID == nil || *d.RoomID != *e.RoomID {
		return
	}
	a, err := s.Exams.AddAlert(ctx, e.ID, d.ID, d.Name, v)
	if err != nil {
		s.Log.Error("store alert", "err", err)
		return
	}
	a.ExamName, a.ExamMode = e.Name, e.Settings.Mode // for the console-wide alert center
	s.browsers.broadcast("alert.new", a)
}

func (s *Server) handleExamAlerts(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	list, err := s.Exams.Alerts(r.Context(), id, 0)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// handleAckAlert acknowledges an alert ("seen, keep it blocked"). With
// {"all_matching": true} it acknowledges every open alert of the same exam,
// kind and name, so one decision covers a whole room.
func (s *Server) handleAckAlert(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid alert id")
		return
	}
	var req struct {
		AllMatching bool `json:"all_matching"`
	}
	if r.ContentLength > 0 && !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	user := userFrom(ctx).Username
	a, err := s.Exams.Alert(ctx, id)
	if err != nil || a.AcknowledgedBy != "" {
		writeError(w, http.StatusNotFound, "alert not found or already acknowledged")
		return
	}
	var acked []exam.Alert
	if req.AllMatching {
		acked, err = s.Exams.AcknowledgeMatching(ctx, a.ExamID, a.Kind, a.Name, user)
	} else {
		var one exam.Alert
		if one, err = s.Exams.Acknowledge(ctx, id, user); err == nil {
			acked = []exam.Alert{one}
		}
	}
	if err != nil || len(acked) == 0 {
		writeError(w, http.StatusNotFound, "alert not found or already acknowledged")
		return
	}
	detail := a.Kind + ": " + a.Name
	target := a.DeviceName
	if len(acked) > 1 {
		target = fmt.Sprintf("%d devices", len(acked))
	}
	s.Audit.RecordExam(ctx, a.ExamID, user, audit.ActionAlertAck, target, detail, "")
	for _, x := range acked {
		s.browsers.broadcast("alert.updated", x)
	}
	writeJSON(w, http.StatusOK, acked[0])
}

// handleOpenAlerts lists open alerts of running exams for the console-wide
// alert center (loaded at sign-in and after a reconnect).
func (s *Server) handleOpenAlerts(w http.ResponseWriter, r *http.Request) {
	list, err := s.Exams.OpenAlerts(r.Context(), 0)
	if err != nil {
		s.storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Readiness is one device's checklist before and during an exam.
type Readiness struct {
	DeviceID    string `json:"device_id"`
	Name        string `json:"name"`
	Online      bool   `json:"online"`
	User        string `json:"user"`
	Helper      bool   `json:"helper"` // desktop helper running (always true for ChromeOS)
	ClockSkewMs *int64 `json:"clock_skew_ms"`
	ClockOK     bool   `json:"clock_ok"`
	PolicyOK    bool   `json:"policy_ok"`
	FilesDone   int    `json:"files_done"`
	FilesTotal  int    `json:"files_total"`
	Locked      bool   `json:"locked"`
	Violations  int    `json:"violations"`
	Ready       bool   `json:"ready"`
}

func (s *Server) handleExamReadiness(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	ctx := r.Context()
	e, err := s.Exams.Get(ctx, id)
	if err != nil {
		s.examError(w, err)
		return
	}
	// Per device: how many of the exam's transfers are done.
	done := map[string]int{}
	total := 0
	for _, tid := range e.TransferIDs {
		t, err := s.Files.GetTransfer(ctx, tid)
		if err != nil {
			continue
		}
		total++
		for _, tg := range t.Targets {
			if tg.Status == protocol.TransferDone {
				done[tg.DeviceID]++
			}
		}
	}
	want := e.Policy()
	out := []Readiness{}
	for _, d := range s.roomDevices(ctx, e.RoomID) {
		s.Registry.Annotate(&d)
		rd := Readiness{DeviceID: d.ID, Name: d.Name, Online: d.Online, ClockSkewMs: d.ClockSkewMs,
			FilesDone: done[d.ID], FilesTotal: total}
		if t := d.Telemetry; t != nil {
			rd.User, rd.Locked, rd.Violations = t.User, t.Locked, len(t.Violations)
			rd.Helper = t.Helper || browserAgent(d)
		}
		rd.ClockOK = d.ClockSkewMs != nil && abs(*d.ClockSkewMs) <= maxClockSkewMs
		if got, ok := s.policies.get(d.ID); ok {
			rd.PolicyOK = got.ExamID == want.ExamID && got.Active == want.Active
		}
		rd.Ready = rd.Online && rd.Helper && rd.ClockOK && rd.PolicyOK && rd.FilesDone == rd.FilesTotal
		out = append(out, rd)
	}
	writeJSON(w, http.StatusOK, out)
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// handleExamReport downloads the exam's alerts and audit entries as one CSV,
// oldest first, for the proctor to keep after the exam.
func (s *Server) handleExamReport(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exam id")
		return
	}
	ctx := r.Context()
	e, err := s.Exams.Get(ctx, id)
	if err != nil {
		s.examError(w, err)
		return
	}
	alerts, err := s.Exams.Alerts(ctx, id, 1000)
	if err != nil {
		s.storeError(w, err)
		return
	}
	// By exam_id; the name only matches rows from before migration 0010. Paged, because a
	// resumed exam in a big room writes a LOCK/UNLOCK row per device per step and can pass 500.
	var entries []audit.Entry
	f := audit.Filter{ExamID: e.ID, Limit: 500}
	f.Query = e.Name // legacy fallback only: List applies it to rows with no exam_id
	for {
		page, err := s.Audit.List(ctx, f)
		if err != nil {
			s.storeError(w, err)
			return
		}
		entries = append(entries, page...)
		if len(page) < f.Limit {
			break
		}
		f.BeforeID = page[len(page)-1].ID
	}

	type row struct {
		at   int64
		cols []string
	}
	ts := func(sec int64) string { return time.Unix(sec, 0).Format("2006-01-02 15:04:05") }
	var rows []row
	// Both lists come newest first; walk them backwards so equal times keep their order.
	for i := len(entries) - 1; i >= 0; i-- {
		en := entries[i]
		rows = append(rows, row{en.CreatedAt, []string{ts(en.CreatedAt), "audit", en.Target,
			en.Action, en.Detail, en.Actor, ""}})
	}
	for i := len(alerts) - 1; i >= 0; i-- {
		a := alerts[i]
		ackAt := ""
		if a.AcknowledgedAt != nil {
			ackAt = ts(*a.AcknowledgedAt)
		}
		rows = append(rows, row{a.CreatedAt, []string{ts(a.CreatedAt), "alert", a.DeviceName,
			a.Kind + ": " + a.Name, a.Detail, a.AcknowledgedBy, ackAt}})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at < rows[j].at })

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="exam-%d-%s.csv"`, e.ID, slug(e.Name)))
	w.Write([]byte("\uFEFF")) // BOM so Excel reads UTF-8
	cw := csv.NewWriter(w)
	cw.Write([]string{"time", "source", "device_or_target", "event", "detail", "by", "acknowledged_at"})
	for _, rw := range rows {
		for i, c := range rw.cols {
			rw.cols[i] = csvSafe(c)
		}
		cw.Write(rw.cols)
	}
	cw.Flush()
}

// csvSafe stops a cell from running as a spreadsheet formula: process and URL
// names come from student machines.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// slug makes a name safe for a download file name.
func slug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
