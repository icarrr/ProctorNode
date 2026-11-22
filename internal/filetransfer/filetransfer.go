// Package filetransfer stores uploaded files and tracks their distribution
// to devices (PRD §16–17). Agents pull content from the console; the console
// only tracks who should have what and how far each download got.
package filetransfer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/protocol"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrTooLarge   = errors.New("file is too large")
	ErrBadName    = errors.New("invalid file name")
	ErrBadDestDir = errors.New("destination must be an absolute path (e.g. C:\\Exams or /srv/exams)")
	ErrNotTarget  = errors.New("device is not a target of this transfer")
)

// DefaultMaxSize is the upload limit (4 GiB).
const DefaultMaxSize int64 = 4 << 30

// File is an uploaded file in the library.
type File struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	UploadedBy string `json:"uploaded_by"`
	CreatedAt  int64  `json:"created_at"`
	storedName string
}

// Target is one device's progress on a transfer.
type Target struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	Status     string `json:"status"`
	Bytes      int64  `json:"bytes"`
	Error      string `json:"error"`
	UpdatedAt  int64  `json:"updated_at"`
}

// Transfer is a file sent to a set of devices.
type Transfer struct {
	ID        int64    `json:"id"`
	File      File     `json:"file"`
	DestDir   string   `json:"dest_dir"`
	CreatedBy string   `json:"created_by"`
	CreatedAt int64    `json:"created_at"`
	Targets   []Target `json:"targets"`
}

// Store is the library plus transfer bookkeeping.
type Store struct {
	DB      *sql.DB
	Dir     string // where uploaded content lives
	MaxSize int64
	Now     func() time.Time
}

func New(db *sql.DB, dir string) *Store {
	return &Store{DB: db, Dir: dir, MaxSize: DefaultMaxSize, Now: time.Now}
}

// CleanName reduces a client-supplied name to a safe base name, accepting
// both / and \ separators (uploads may come from any OS).
func CleanName(name string) (string, error) {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, 0) || len(name) > 255 {
		return "", ErrBadName
	}
	return name, nil
}

var windowsAbs = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// ValidDestDir accepts "" (agent default) or an absolute path for either OS.
// The agent runs on a different OS than the console, so filepath.IsAbs
// cannot be used here.
func ValidDestDir(d string) bool {
	return d == "" || strings.HasPrefix(d, "/") || windowsAbs.MatchString(d) || strings.HasPrefix(d, `\\`)
}

// Upload streams r into the library, hashing as it writes.
func (s *Store) Upload(ctx context.Context, name string, r io.Reader, user string) (File, error) {
	name, err := CleanName(name)
	if err != nil {
		return File{}, err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return File{}, err
	}
	tmp, err := os.CreateTemp(s.Dir, ".upload-*")
	if err != nil {
		return File{}, err
	}
	defer os.Remove(tmp.Name()) // no-op after successful rename

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, s.MaxSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return File{}, fmt.Errorf("store upload: %w", err)
	}
	if n > s.MaxSize {
		return File{}, ErrTooLarge
	}

	f := File{Name: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil)), UploadedBy: user,
		CreatedAt: s.Now().Unix(), storedName: auth.NewToken()[:24]}
	if err := os.Rename(tmp.Name(), filepath.Join(s.Dir, f.storedName)); err != nil {
		return File{}, err
	}
	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO files(name, size, sha256, stored_name, uploaded_by, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		f.Name, f.Size, f.SHA256, f.storedName, f.UploadedBy, f.CreatedAt)
	if err != nil {
		os.Remove(filepath.Join(s.Dir, f.storedName))
		return File{}, err
	}
	f.ID, _ = res.LastInsertId()
	return f, nil
}

const fileCols = "id, name, size, sha256, stored_name, uploaded_by, created_at"

func scanFile(row interface{ Scan(...any) error }) (File, error) {
	var f File
	err := row.Scan(&f.ID, &f.Name, &f.Size, &f.SHA256, &f.storedName, &f.UploadedBy, &f.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

// GetFile returns one library entry.
func (s *Store) GetFile(ctx context.Context, id int64) (File, error) {
	return scanFile(s.DB.QueryRowContext(ctx, "SELECT "+fileCols+" FROM files WHERE id = ?", id))
}

// ListFiles returns the library, newest first.
func (s *Store) ListFiles(ctx context.Context) ([]File, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT "+fileCols+" FROM files ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []File{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, f)
	}
	return list, rows.Err()
}

// DeleteFile removes a library entry, its content and its transfer history.
func (s *Store) DeleteFile(ctx context.Context, id int64) (File, error) {
	f, err := s.GetFile(ctx, id)
	if err != nil {
		return f, err
	}
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM files WHERE id = ?", id); err != nil {
		return f, err
	}
	os.Remove(filepath.Join(s.Dir, f.storedName))
	return f, nil
}

// Open returns the content of a file for serving.
func (s *Store) Open(f File) (*os.File, error) {
	return os.Open(filepath.Join(s.Dir, f.storedName))
}

// CreateTransfer records a send of fileID to deviceIDs (all start queued).
func (s *Store) CreateTransfer(ctx context.Context, fileID int64, deviceIDs []string, destDir, user string) (Transfer, error) {
	if !ValidDestDir(destDir) {
		return Transfer{}, ErrBadDestDir
	}
	if _, err := s.GetFile(ctx, fileID); err != nil {
		return Transfer{}, err
	}
	now := s.Now().Unix()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Transfer{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "INSERT INTO transfers(file_id, dest_dir, created_by, created_at) VALUES (?, ?, ?, ?)",
		fileID, destDir, user, now)
	if err != nil {
		return Transfer{}, err
	}
	id, _ := res.LastInsertId()
	for _, d := range deviceIDs {
		if _, err := tx.ExecContext(ctx,
			"INSERT OR IGNORE INTO transfer_targets(transfer_id, device_id, status, updated_at) VALUES (?, ?, ?, ?)",
			id, d, protocol.TransferQueued, now); err != nil {
			return Transfer{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Transfer{}, err
	}
	return s.GetTransfer(ctx, id)
}

// GetTransfer returns one transfer with its targets.
func (s *Store) GetTransfer(ctx context.Context, id int64) (Transfer, error) {
	list, err := s.listTransfers(ctx, "WHERE t.id = ?", []any{id}, 1)
	if err != nil {
		return Transfer{}, err
	}
	if len(list) == 0 {
		return Transfer{}, ErrNotFound
	}
	return list[0], nil
}

// ListTransfers returns recent transfers, optionally only those that include deviceID.
func (s *Store) ListTransfers(ctx context.Context, deviceID string, limit int) ([]Transfer, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if deviceID != "" {
		return s.listTransfers(ctx,
			"WHERE t.id IN (SELECT transfer_id FROM transfer_targets WHERE device_id = ?)", []any{deviceID}, limit)
	}
	return s.listTransfers(ctx, "", nil, limit)
}

func (s *Store) listTransfers(ctx context.Context, where string, args []any, limit int) ([]Transfer, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.id, t.dest_dir, t.created_by, t.created_at,
		       f.id, f.name, f.size, f.sha256, f.stored_name, f.uploaded_by, f.created_at
		FROM transfers t JOIN files f ON f.id = t.file_id `+where+`
		ORDER BY t.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	var list []Transfer
	index := map[int64]int{}
	for rows.Next() {
		var t Transfer
		if err := rows.Scan(&t.ID, &t.DestDir, &t.CreatedBy, &t.CreatedAt,
			&t.File.ID, &t.File.Name, &t.File.Size, &t.File.SHA256, &t.File.storedName, &t.File.UploadedBy, &t.File.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		t.Targets = []Target{}
		index[t.ID] = len(list)
		list = append(list, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(list) == 0 {
		return []Transfer{}, err
	}

	ids := make([]any, 0, len(list))
	marks := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
		marks = append(marks, "?")
	}
	trows, err := s.DB.QueryContext(ctx, `
		SELECT tt.transfer_id, tt.device_id, COALESCE(d.name, tt.device_id), tt.status, tt.bytes, tt.error, tt.updated_at
		FROM transfer_targets tt LEFT JOIN devices d ON d.id = tt.device_id
		WHERE tt.transfer_id IN (`+strings.Join(marks, ",")+`)
		ORDER BY d.name COLLATE NOCASE`, ids...)
	if err != nil {
		return nil, err
	}
	defer trows.Close()
	for trows.Next() {
		var tid int64
		var tg Target
		if err := trows.Scan(&tid, &tg.DeviceID, &tg.DeviceName, &tg.Status, &tg.Bytes, &tg.Error, &tg.UpdatedAt); err != nil {
			return nil, err
		}
		i := index[tid]
		list[i].Targets = append(list[i].Targets, tg)
	}
	return list, trows.Err()
}

// Pending returns the fetch jobs a device has not completed yet. They are
// (re)sent whenever the agent connects; the agent resumes partial downloads
// and reports done at once for files it already has.
func (s *Store) Pending(ctx context.Context, deviceID string) ([]protocol.FileFetch, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.id, f.name, f.size, f.sha256, t.dest_dir
		FROM transfer_targets tt
		JOIN transfers t ON t.id = tt.transfer_id
		JOIN files f ON f.id = t.file_id
		WHERE tt.device_id = ? AND tt.status NOT IN (?, ?)
		ORDER BY t.id`, deviceID, protocol.TransferDone, protocol.TransferFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.FileFetch
	for rows.Next() {
		var j protocol.FileFetch
		if err := rows.Scan(&j.TransferID, &j.Name, &j.Size, &j.SHA256, &j.DestDir); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Job returns the fetch job for one target.
func (s *Store) Job(ctx context.Context, transferID int64, deviceID string) (protocol.FileFetch, error) {
	var j protocol.FileFetch
	err := s.DB.QueryRowContext(ctx, `
		SELECT t.id, f.name, f.size, f.sha256, t.dest_dir
		FROM transfer_targets tt JOIN transfers t ON t.id = tt.transfer_id JOIN files f ON f.id = t.file_id
		WHERE tt.transfer_id = ? AND tt.device_id = ?`, transferID, deviceID).
		Scan(&j.TransferID, &j.Name, &j.Size, &j.SHA256, &j.DestDir)
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotTarget
	}
	return j, err
}

// UpdateTarget records progress. A finished target (done) is never moved
// back by a late progress message.
func (s *Store) UpdateTarget(ctx context.Context, transferID int64, deviceID, status string, bytes int64, errMsg string) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE transfer_targets SET status = ?, bytes = ?, error = ?, updated_at = ?
		WHERE transfer_id = ? AND device_id = ? AND status != ?`,
		status, bytes, errMsg, s.Now().Unix(), transferID, deviceID, protocol.TransferDone)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotTarget
	}
	return nil
}

// MarkSent records that the agent accepted the fetch command. It only moves a
// target out of "queued", so it never overrides progress already reported.
func (s *Store) MarkSent(ctx context.Context, transferID int64, deviceID string) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE transfer_targets SET status = ?, updated_at = ?
		WHERE transfer_id = ? AND device_id = ? AND status = ?`,
		protocol.TransferSent, s.Now().Unix(), transferID, deviceID, protocol.TransferQueued)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotTarget
	}
	return nil
}

// Retry re-queues failed targets of a transfer and returns their device ids.
func (s *Store) Retry(ctx context.Context, transferID int64) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		"SELECT device_id FROM transfer_targets WHERE transfer_id = ? AND status = ?", transferID, protocol.TransferFailed)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	_, err = s.DB.ExecContext(ctx,
		"UPDATE transfer_targets SET status = ?, bytes = 0, error = '', updated_at = ? WHERE transfer_id = ? AND status = ?",
		protocol.TransferQueued, s.Now().Unix(), transferID, protocol.TransferFailed)
	return ids, err
}

// FileForTarget returns the transfer's file if deviceID is one of its targets.
func (s *Store) FileForTarget(ctx context.Context, transferID int64, deviceID string) (File, error) {
	f, err := scanFile(s.DB.QueryRowContext(ctx, `
		SELECT f.id, f.name, f.size, f.sha256, f.stored_name, f.uploaded_by, f.created_at
		FROM transfer_targets tt JOIN transfers t ON t.id = tt.transfer_id JOIN files f ON f.id = t.file_id
		WHERE tt.transfer_id = ? AND tt.device_id = ?`, transferID, deviceID))
	if errors.Is(err, ErrNotFound) {
		return f, ErrNotTarget
	}
	return f, err
}
