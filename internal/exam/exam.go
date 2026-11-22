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
// settings; everything else moves forward only.
var next = map[string][]string{
	Preparing: {Ready},
	Ready:     {Running, Preparing},
	Running:   {Finishing},
	Finishing: {Completed},
}

var (
	ErrNotFound      = errors.New("exam not found")
	ErrBadTransition = errors.New("transition not allowed")
	ErrNotEditable   = errors.New("only exams in preparation can be edited")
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

// Update edits an exam in Preparing.
func (s *Store) Update(ctx context.Context, id int64, name string, roomID *int64, set Settings) (Exam, error) {
	e, err := s.Get(ctx, id)
	if err != nil {
		return e, err
	}
	if e.Status != Preparing {
		return e, ErrNotEditable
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
		q += ", started_at = ?"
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
