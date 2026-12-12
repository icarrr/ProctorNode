// Package exam stores exam sessions, their lifecycle and policy alerts
// (PRD §14–15). Side effects of a transition (locking the room, sending files,
// pushing the policy) are orchestrated by the server.
package exam

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/protocol"
)

// Lifecycle states (PRD §14).
const (
	Preparing = "preparing"
	Ready     = "ready"
	Running   = "running"
	Finishing = "finishing"
	Completed = "completed"
)

// next lists the allowed transitions. Ready can go back to Preparing to fix
// settings and Completed can be resumed; everything else moves forward only.
var next = map[string][]string{
	Preparing: {Ready},
	Ready:     {Running, Preparing},
	Running:   {Finishing},
	Finishing: {Completed},
	Completed: {Running},
}

var (
	ErrNotFound      = errors.New("exam not found")
	ErrBadTransition = errors.New("transition not allowed")
	ErrNotEditable   = errors.New("completed exams can't be edited")
	ErrNotAllowList  = errors.New("only allow-list exams can allow an item")
	ErrConflict      = errors.New("exam changed meanwhile; reload")
)

// CanTransition reports whether from → to is allowed.
func CanTransition(from, to string) bool {
	for _, s := range next[from] {
		if s == to {
			return true
		}
	}
	return false
}

// IsActive reports whether the exam currently affects its room's devices.
func IsActive(status string) bool { return status == Ready || status == Running || status == Finishing }

// Settings are the operator-chosen rules of an exam.
type Settings struct {
	Mode             string   `json:"mode"` // protocol.PolicyBlocklist | PolicyAllowlist
	Apps             []string `json:"apps"`
	URLs             []string `json:"urls"`
	LockUntilRunning bool     `json:"lock_until_running"` // lock at Ready, unlock at Running
	LockOnFinish     bool     `json:"lock_on_finish"`     // lock at Finishing
	FileIDs          []int64  `json:"file_ids"`           // sent to the room at Ready
}

// Normalize trims patterns and validates the mode.
func (s *Settings) Normalize() error {
	if s.Mode == "" {
		s.Mode = protocol.PolicyBlocklist
	}
	if s.Mode != protocol.PolicyBlocklist && s.Mode != protocol.PolicyAllowlist {
		return fmt.Errorf("mode must be %q or %q", protocol.PolicyBlocklist, protocol.PolicyAllowlist)
	}
	s.Apps = cleanList(s.Apps)
	s.URLs = cleanList(s.URLs)
	if s.FileIDs == nil {
		s.FileIDs = []int64{}
	}
	return nil
}

func cleanList(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !seen[strings.ToLower(v)] {
			seen[strings.ToLower(v)] = true
			out = append(out, v)
		}
	}
	return out
}

// Exam is one session.
type Exam struct {
	ID          int64    `json:"id"`
	Name        string   `json:"name"`
	RoomID      *int64   `json:"room_id"`
	Status      string   `json:"status"`
	Settings    Settings `json:"settings"`
	TransferIDs []int64  `json:"transfer_ids"`
	CreatedBy   string   `json:"created_by"`
	CreatedAt   int64    `json:"created_at"`
	StartedAt   *int64   `json:"started_at"`
	EndedAt     *int64   `json:"ended_at"`
}

// Policy is what agents in the room enforce for this exam's current state.
func (e Exam) Policy() protocol.Policy {
	if !IsActive(e.Status) {
		return protocol.Policy{}
	}
	return protocol.Policy{ExamID: e.ID, Active: e.Status == Running, Mode: e.Settings.Mode,
		Apps: e.Settings.Apps, URLs: e.Settings.URLs}
}

// Alert is a policy violation raised during an exam.
type Alert struct {
	ID             int64  `json:"id"`
	ExamID         int64  `json:"exam_id"`
	DeviceID       string `json:"device_id"`
	DeviceName     string `json:"device_name"`
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Detail         string `json:"detail"`
	CreatedAt      int64  `json:"created_at"`
	AcknowledgedBy string `json:"acknowledged_by"`
	AcknowledgedAt *int64 `json:"acknowledged_at"`

	// Not stored: filled for the console-wide alert center so it can name
	// the exam and tell whether "Allow" applies.
	ExamName string `json:"exam_name,omitempty"`
	ExamMode string `json:"exam_mode,omitempty"`
}

// Store persists exams and alerts.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func New(db *sql.DB) *Store { return &Store{DB: db, Now: time.Now} }

const cols = "id, name, room_id, status, settings, transfer_ids, created_by, created_at, started_at, ended_at"

func scan(row interface{ Scan(...any) error }) (Exam, error) {
	var e Exam
	var settings, transfers string
	err := row.Scan(&e.ID, &e.Name, &e.RoomID, &e.Status, &settings, &transfers, &e.CreatedBy, &e.CreatedAt, &e.StartedAt, &e.EndedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, err
	}
	json.Unmarshal([]byte(settings), &e.Settings)
	e.Settings.Normalize()
	json.Unmarshal([]byte(transfers), &e.TransferIDs)
	if e.TransferIDs == nil {
		e.TransferIDs = []int64{}
	}
	return e, nil
}

// Create adds an exam in Preparing.
func (s *Store) Create(ctx context.Context, name string, roomID *int64, set Settings, user string) (Exam, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Exam{}, errors.New("name is required")
	}
	if err := set.Normalize(); err != nil {
		return Exam{}, err
	}
	b, _ := json.Marshal(set)
	res, err := s.DB.ExecContext(ctx,
		"INSERT INTO exams(name, room_id, settings, created_by, created_at) VALUES (?, ?, ?, ?, ?)",
		name, roomID, string(b), user, s.Now().Unix())
	if err != nil {
		return Exam{}, err
	}
	id, _ := res.LastInsertId()
	return s.Get(ctx, id)
}

func (s *Store) Get(ctx context.Context, id int64) (Exam, error) {
	return scan(s.DB.QueryRowContext(ctx, "SELECT "+cols+" FROM exams WHERE id = ?", id))
}

// List returns exams, active ones first, then newest.
func (s *Store) List(ctx context.Context) ([]Exam, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+cols+` FROM exams
		ORDER BY CASE status WHEN 'running' THEN 0 WHEN 'finishing' THEN 1 WHEN 'ready' THEN 2 WHEN 'preparing' THEN 3 ELSE 4 END, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Exam{}
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, e)
	}
	return list, rows.Err()
}

// Update edits an exam in Preparing: everything, including room, files and
// lock options. Active exams use UpdateRules.
func (s *Store) Update(ctx context.Context, id int64, name string, roomID *int64, set Settings) (Exam, error) {
	e, err := s.Get(ctx, id)
	if err != nil {
		return e, err
	}
	if e.Status != Preparing {
		return e, ErrNotEditable // callers route active exams to UpdateRules
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return e, errors.New("name is required")
	}
	if err := set.Normalize(); err != nil {
		return e, err
	}
	b, _ := json.Marshal(set)
	res, err := s.DB.ExecContext(ctx, "UPDATE exams SET name = ?, room_id = ?, settings = ? WHERE id = ? AND status = ?",
		name, roomID, string(b), id, Preparing)
	if err != nil {
		return e, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e, ErrConflict
	}
	return s.Get(ctx, id)
}

// UpdateRules edits an active exam (Ready, Running, Finishing): only the name
// and the rules (mode, apps, websites). Room, files and lock options were
// acted on at Ready and stay as they are. It returns the exam before and
// after, so the caller can describe the change.
func (s *Store) UpdateRules(ctx context.Context, id int64, name string, set Settings) (before, after Exam, err error) {
	before, err = s.Get(ctx, id)
	if err != nil {
		return before, before, err
	}
	if !IsActive(before.Status) {
		return before, before, ErrNotEditable
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return before, before, errors.New("name is required")
	}
	next := before.Settings
	next.Mode, next.Apps, next.URLs = set.Mode, set.Apps, set.URLs
	if err := next.Normalize(); err != nil {
		return before, before, err
	}
	b, _ := json.Marshal(next)
	res, err := s.DB.ExecContext(ctx, "UPDATE exams SET name = ?, settings = ? WHERE id = ? AND status = ?",
		name, string(b), id, before.Status)
	if err != nil {
		return before, before, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return before, before, ErrConflict
	}
	after, err = s.Get(ctx, id)
	return before, after, err
}

// AllowItem adds what an alert reported (an app or a website host) to an
// active allow-list exam. The append is a compare-and-set on the stored
// settings, retried, so two operators allowing at once both land.
func (s *Store) AllowItem(ctx context.Context, id int64, kind, name string) (Exam, error) {
	return s.editItem(ctx, id, kind, name, true)
}

// RevokeItem undoes AllowItem: it removes the app or website host from an
// active allow-list exam (case-insensitive), so it is blocked again. Same
// compare-and-set as AllowItem.
func (s *Store) RevokeItem(ctx context.Context, id int64, kind, name string) (Exam, error) {
	return s.editItem(ctx, id, kind, name, false)
}

func (s *Store) editItem(ctx context.Context, id int64, kind, name string, add bool) (Exam, error) {
	edit := func(list []string) []string {
		if add {
			return append(append([]string{}, list...), name)
		}
		out := []string{}
		for _, v := range list {
			if !strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(name)) {
				out = append(out, v)
			}
		}
		return out
	}
	for attempt := 0; attempt < 5; attempt++ {
		var raw string // stored JSON, the compare-and-set key
		if err := s.DB.QueryRowContext(ctx, "SELECT settings FROM exams WHERE id = ?", id).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return Exam{}, ErrNotFound
			}
			return Exam{}, err
		}
		e, err := s.Get(ctx, id)
		if err != nil {
			return e, err
		}
		if !IsActive(e.Status) {
			return e, ErrNotEditable
		}
		if e.Settings.Mode != protocol.PolicyAllowlist {
			return e, ErrNotAllowList
		}
		set := e.Settings
		switch kind {
		case "unlisted_app":
			set.Apps = edit(set.Apps)
		case "unlisted_url":
			set.URLs = edit(set.URLs)
		default:
			return e, fmt.Errorf("cannot allow or revoke a %q alert", kind)
		}
		set.Normalize()
		b, _ := json.Marshal(set)
		res, err := s.DB.ExecContext(ctx, "UPDATE exams SET settings = ? WHERE id = ? AND settings = ?", string(b), id, raw)
		if err != nil {
			return e, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			return s.Get(ctx, id)
		}
	}
	return Exam{}, ErrConflict
}

// OpenAlerts lists unacknowledged alerts of running exams, newest first,
// with exam name and mode (the console-wide alert center).
func (s *Store) OpenAlerts(ctx context.Context, limit int) ([]Alert, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT a.id, a.exam_id, a.device_id, a.device_name, a.kind, a.name, a.detail, a.created_at,
		       a.acknowledged_by, a.acknowledged_at, e.name, e.settings
		FROM alerts a JOIN exams e ON e.id = a.exam_id
		WHERE a.acknowledged_by = '' AND e.status = ?
		ORDER BY a.id DESC LIMIT ?`, Running, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Alert{}
	for rows.Next() {
		var a Alert
		var settings string
		if err := rows.Scan(&a.ID, &a.ExamID, &a.DeviceID, &a.DeviceName, &a.Kind, &a.Name, &a.Detail,
			&a.CreatedAt, &a.AcknowledgedBy, &a.AcknowledgedAt, &a.ExamName, &settings); err != nil {
			return nil, err
		}
		var set Settings
		json.Unmarshal([]byte(settings), &set)
		set.Normalize()
		a.ExamMode = set.Mode
		list = append(list, a)
	}
	return list, rows.Err()
}

// AcknowledgeMatching acknowledges every open alert of an exam with the same
// kind and name (one decision for a site 25 students tried) and returns them.
func (s *Store) AcknowledgeMatching(ctx context.Context, examID int64, kind, name, user string) ([]Alert, error) {
	rows, err := s.DB.QueryContext(ctx,
		"SELECT id FROM alerts WHERE exam_id = ? AND kind = ? AND name = ? AND acknowledged_by = ''", examID, kind, name)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []Alert{}
	for _, id := range ids {
		if a, err := s.Acknowledge(ctx, id, user); err == nil { // skips ones someone else just acknowledged
			out = append(out, a)
		}
	}
	return out, nil
}

// Alert returns one alert.
func (s *Store) Alert(ctx context.Context, alertID int64) (Alert, error) {
	var a Alert
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, exam_id, device_id, device_name, kind, name, detail, created_at, acknowledged_by, acknowledged_at
		FROM alerts WHERE id = ?`, alertID).Scan(&a.ID, &a.ExamID, &a.DeviceID, &a.DeviceName, &a.Kind, &a.Name,
		&a.Detail, &a.CreatedAt, &a.AcknowledgedBy, &a.AcknowledgedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// Delete removes an exam that is not active.
func (s *Store) Delete(ctx context.Context, id int64) (Exam, error) {
	e, err := s.Get(ctx, id)
	if err != nil {
		return e, err
	}
	if IsActive(e.Status) {
		return e, errors.New("finish the exam before deleting it")
	}
	_, err = s.DB.ExecContext(ctx, "DELETE FROM exams WHERE id = ?", id)
	return e, err
}

// Transition moves an exam from → to atomically (compare-and-set on status).
func (s *Store) Transition(ctx context.Context, id int64, from, to string) (Exam, error) {
	if !CanTransition(from, to) {
		return Exam{}, fmt.Errorf("%w: %s → %s", ErrBadTransition, from, to)
	}
	now := s.Now().Unix()
	q := "UPDATE exams SET status = ?"
	args := []any{to}
	switch to {
	case Running:
		// A resumed exam keeps its original start time and is no longer ended.
		q += ", started_at = COALESCE(started_at, ?), ended_at = NULL"
		args = append(args, now)
	case Completed:
		q += ", ended_at = ?"
		args = append(args, now)
	case Preparing:
		q += ", transfer_ids = '[]'"
	}
	res, err := s.DB.ExecContext(ctx, q+" WHERE id = ? AND status = ?", append(args, id, from)...)
	if err != nil {
		return Exam{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Exam{}, ErrConflict
	}
	return s.Get(ctx, id)
}

// SetTransfers records the file transfers created for the exam.
func (s *Store) SetTransfers(ctx context.Context, id int64, ids []int64) error {
	if ids == nil {
		ids = []int64{}
	}
	b, _ := json.Marshal(ids)
	_, err := s.DB.ExecContext(ctx, "UPDATE exams SET transfer_ids = ? WHERE id = ?", string(b), id)
	return err
}

// ActiveInRoom returns the room's active exam, if any.
func (s *Store) ActiveInRoom(ctx context.Context, roomID int64) (Exam, bool, error) {
	e, err := scan(s.DB.QueryRowContext(ctx, "SELECT "+cols+` FROM exams
		WHERE room_id = ? AND status IN ('ready', 'running', 'finishing') ORDER BY id DESC LIMIT 1`, roomID))
	if errors.Is(err, ErrNotFound) {
		return e, false, nil
	}
	return e, err == nil, err
}

// AddAlert records a violation.
func (s *Store) AddAlert(ctx context.Context, examID int64, deviceID, deviceName string, v protocol.Violation) (Alert, error) {
	a := Alert{ExamID: examID, DeviceID: deviceID, DeviceName: deviceName, Kind: v.Kind, Name: v.Name, Detail: v.Detail, CreatedAt: s.Now().Unix()}
	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO alerts(exam_id, device_id, device_name, kind, name, detail, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ExamID, a.DeviceID, a.DeviceName, a.Kind, a.Name, a.Detail, a.CreatedAt)
	if err != nil {
		return a, err
	}
	a.ID, _ = res.LastInsertId()
	return a, nil
}

// Alerts lists an exam's alerts, newest first.
func (s *Store) Alerts(ctx context.Context, examID int64, limit int) ([]Alert, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, exam_id, device_id, device_name, kind, name, detail, created_at, acknowledged_by, acknowledged_at
		FROM alerts WHERE exam_id = ? ORDER BY id DESC LIMIT ?`, examID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Alert{}
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.ExamID, &a.DeviceID, &a.DeviceName, &a.Kind, &a.Name, &a.Detail,
			&a.CreatedAt, &a.AcknowledgedBy, &a.AcknowledgedAt); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// Acknowledge marks an alert as seen by an operator.
func (s *Store) Acknowledge(ctx context.Context, alertID int64, user string) (Alert, error) {
	res, err := s.DB.ExecContext(ctx,
		"UPDATE alerts SET acknowledged_by = ?, acknowledged_at = ? WHERE id = ? AND acknowledged_by = ''",
		user, s.Now().Unix(), alertID)
	if err != nil {
		return Alert{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Alert{}, ErrNotFound
	}
	var a Alert
	err = s.DB.QueryRowContext(ctx, `
		SELECT id, exam_id, device_id, device_name, kind, name, detail, created_at, acknowledged_by, acknowledged_at
		FROM alerts WHERE id = ?`, alertID).Scan(&a.ID, &a.ExamID, &a.DeviceID, &a.DeviceName, &a.Kind, &a.Name,
		&a.Detail, &a.CreatedAt, &a.AcknowledgedBy, &a.AcknowledgedAt)
	return a, err
}
