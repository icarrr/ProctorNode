// Package device stores registered devices and rooms, and tracks live
// presence (connection, telemetry, status) in memory.
package device

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/protocol"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrNameRequired = errors.New("name is required")
	ErrNameTaken    = errors.New("name already in use")
)

// Device is the persistent record plus the live fields filled by Registry.
type Device struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Hostname     string                `json:"hostname"`
	OS           string                `json:"os"`
	OSVersion    string                `json:"os_version"`
	Arch         string                `json:"arch"`
	AgentType    string                `json:"agent_type"`
	AgentVersion string                `json:"agent_version"`
	IP           string                `json:"ip"`
	Capabilities protocol.Capabilities `json:"capabilities"`
	Approved     bool                  `json:"approved"`
	RoomID       *int64                `json:"room_id"`
	LastSeen     *int64                `json:"last_seen"`
	CreatedAt    int64                 `json:"created_at"`
	LockDesired  bool                  `json:"lock_desired"`
	LockMessage  string                `json:"lock_message"`

	// Live fields (not stored).
	Online      bool                `json:"online"`
	Status      Status              `json:"status"`
	Telemetry   *protocol.Telemetry `json:"telemetry"`
	ClockSkewMs *int64              `json:"clock_skew_ms"` // agent clock minus console clock
}

// Room groups devices.
type Room struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	DeviceCount int    `json:"device_count"`
	CreatedAt   int64  `json:"created_at"`
}

// Registration is what an agent sends to enroll.
type Registration struct {
	MachineID string
	Hostname  string
	OS        string
	OSVersion string
	Arch      string
	AgentType string
	IP        string
}

// Store is the SQLite-backed device and room repository.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func NewStore(db *sql.DB) *Store { return &Store{DB: db, Now: time.Now} }

const deviceCols = `id, name, hostname, os, os_version, arch, agent_type, agent_version, ip,
	capabilities, approved, room_id, last_seen, created_at, lock_desired, lock_message`

func scanDevice(row interface{ Scan(...any) error }) (Device, error) {
	var d Device
	var caps string
	err := row.Scan(&d.ID, &d.Name, &d.Hostname, &d.OS, &d.OSVersion, &d.Arch, &d.AgentType,
		&d.AgentVersion, &d.IP, &caps, &d.Approved, &d.RoomID, &d.LastSeen, &d.CreatedAt, &d.LockDesired, &d.LockMessage)
	if err != nil {
		return d, err
	}
	if caps != "" {
		json.Unmarshal([]byte(caps), &d.Capabilities)
	}
	d.Status = StatusOffline
	return d, nil
}

// Register creates a pending device, or re-registers a known machine.
// It returns the device id and a fresh secret token (shown only once).
//
// Re-registration rotates the token and resets approval while keeping the
// name and room: a valid enrollment token plus a copied machine id must not be
// enough to take over an approved device silently.
func (s *Store) Register(ctx context.Context, r Registration) (id, token string, err error) {
	r.MachineID = strings.TrimSpace(r.MachineID)
	if r.MachineID == "" {
		return "", "", errors.New("machine_id is required")
	}
	if r.AgentType == "" {
		r.AgentType = "native"
	}
	token = auth.NewToken()
	now := s.Now().Unix()

	err = s.DB.QueryRowContext(ctx, "SELECT id FROM devices WHERE machine_id = ?", r.MachineID).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id = newDeviceID()
		name := r.Hostname
		if name == "" {
			name = id
		}
		_, err = s.DB.ExecContext(ctx, `
			INSERT INTO devices(id, machine_id, token_hash, name, hostname, os, os_version, arch, agent_type, ip, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, r.MachineID, auth.HashToken(token), name, r.Hostname, r.OS, r.OSVersion, r.Arch, r.AgentType, r.IP, now)
	case err == nil:
		_, err = s.DB.ExecContext(ctx, `
			UPDATE devices SET token_hash = ?, approved = 0, hostname = ?, os = ?, os_version = ?, arch = ?, agent_type = ?, ip = ?
			WHERE id = ?`,
			auth.HashToken(token), r.Hostname, r.OS, r.OSVersion, r.Arch, r.AgentType, r.IP, id)
	}
	if err != nil {
		return "", "", fmt.Errorf("register device: %w", err)
	}
	return id, token, nil
}

func newDeviceID() string {
	// 12 url-safe chars from a fresh random token; ample for a LAN fleet.
	return "dev_" + auth.NewToken()[:12]
}

// Authenticate checks a device's credentials and returns its record.
func (s *Store) Authenticate(ctx context.Context, id, token string) (Device, error) {
	var hash string
	if err := s.DB.QueryRowContext(ctx, "SELECT token_hash FROM devices WHERE id = ?", id).Scan(&hash); err != nil {
		return Device{}, auth.ErrInvalidToken
	}
	if !auth.TokenMatches(token, hash) {
		return Device{}, auth.ErrInvalidToken
	}
	return s.Get(ctx, id)
}

// UpdateFromHello stores what the agent reported on connect.
func (s *Store) UpdateFromHello(ctx context.Context, id string, h protocol.Hello, ip string) error {
	caps, _ := json.Marshal(h.Capabilities)
	_, err := s.DB.ExecContext(ctx, `
		UPDATE devices SET hostname = ?, os = ?, os_version = ?, arch = ?, agent_type = ?, agent_version = ?,
			ip = ?, capabilities = ?, last_seen = ?
		WHERE id = ?`,
		h.Hostname, h.OS, h.OSVersion, h.Arch, h.AgentType, h.AgentVersion, ip, string(caps), s.Now().Unix(), id)
	return err
}

// TouchLastSeen records when the device was last connected.
func (s *Store) TouchLastSeen(ctx context.Context, id string, t time.Time) error {
	_, err := s.DB.ExecContext(ctx, "UPDATE devices SET last_seen = ? WHERE id = ?", t.Unix(), id)
	return err
}

// Get returns one device.
func (s *Store) Get(ctx context.Context, id string) (Device, error) {
	d, err := scanDevice(s.DB.QueryRowContext(ctx, "SELECT "+deviceCols+" FROM devices WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// List returns all devices ordered by name.
func (s *Store) List(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+deviceCols+" FROM devices ORDER BY name COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// Update sets name, room and (optionally) approval. A nil roomID clears the room.
func (s *Store) Update(ctx context.Context, id, name string, roomID *int64, approve bool) (Device, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Device{}, ErrNameRequired
	}
	q := "UPDATE devices SET name = ?, room_id = ?"
	if approve {
		q += ", approved = 1"
	}
	res, err := s.DB.ExecContext(ctx, q+" WHERE id = ?", name, roomID, id)
	if err != nil {
		if strings.Contains(err.Error(), "FOREIGN KEY") {
			return Device{}, fmt.Errorf("room %d: %w", *roomID, ErrNotFound)
		}
		return Device{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Device{}, ErrNotFound
	}
	return s.Get(ctx, id)
}

// SetLock stores the desired lock state.
func (s *Store) SetLock(ctx context.Context, id string, locked bool, message string) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE devices SET lock_desired = ?, lock_message = ? WHERE id = ?", locked, message, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes a device; its token stops working immediately.
func (s *Store) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM devices WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Rooms ----------------------------------------------------------------------

// ListRooms returns rooms with their device counts.
func (s *Store) ListRooms(ctx context.Context) ([]Room, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT r.id, r.name, r.created_at, count(d.id)
		FROM rooms r LEFT JOIN devices d ON d.room_id = r.id
		GROUP BY r.id ORDER BY r.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Room{}
	for rows.Next() {
		var r Room
		if err := rows.Scan(&r.ID, &r.Name, &r.CreatedAt, &r.DeviceCount); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// GetRoom returns one room.
func (s *Store) GetRoom(ctx context.Context, id int64) (Room, error) {
	var r Room
	err := s.DB.QueryRowContext(ctx, `
		SELECT r.id, r.name, r.created_at, (SELECT count(*) FROM devices WHERE room_id = r.id)
		FROM rooms r WHERE r.id = ?`, id).Scan(&r.ID, &r.Name, &r.CreatedAt, &r.DeviceCount)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// CreateRoom adds a room.
func (s *Store) CreateRoom(ctx context.Context, name string) (Room, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Room{}, ErrNameRequired
	}
	now := s.Now().Unix()
	res, err := s.DB.ExecContext(ctx, "INSERT INTO rooms(name, created_at) VALUES (?, ?)", name, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Room{}, ErrNameTaken
		}
		return Room{}, err
	}
	id, _ := res.LastInsertId()
	return Room{ID: id, Name: name, CreatedAt: now}, nil
}

// RenameRoom changes a room's name.
func (s *Store) RenameRoom(ctx context.Context, id int64, name string) (Room, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Room{}, ErrNameRequired
	}
	res, err := s.DB.ExecContext(ctx, "UPDATE rooms SET name = ? WHERE id = ?", name, id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Room{}, ErrNameTaken
		}
		return Room{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Room{}, ErrNotFound
	}
	return s.GetRoom(ctx, id)
}

// DeleteRoom removes a room; its devices become unassigned.
func (s *Store) DeleteRoom(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM rooms WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
