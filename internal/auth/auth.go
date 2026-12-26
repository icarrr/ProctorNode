// Package auth handles operator accounts, browser sessions and device
// tokens. Secrets are never stored in plain text: passwords use
// bcrypt, random tokens are stored as SHA-256 hashes.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var (
	ErrLastUser           = errors.New("cannot delete the last operator")
	ErrUserNotFound       = errors.New("operator not found")
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrUserExists         = errors.New("user already exists")
	ErrLastAdmin          = errors.New("at least one admin must remain")
	ErrInvalidRole        = errors.New("role must be admin or proctor")
)

// SessionTTL is how long a browser session stays valid.
const SessionTTL = 12 * time.Hour

// MinPasswordLen is enforced on every password set.
const MinPasswordLen = 8

// NewToken returns a URL-safe random token with 256 bits of entropy.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand failed: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// HashToken returns the hex SHA-256 of a token, for storage and lookup.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TokenMatches compares a presented token against a stored hash in constant time.
func TokenMatches(token, storedHash string) bool {
	return subtle.ConstantTimeCompare([]byte(HashToken(token)), []byte(storedHash)) == 1
}

// Operator roles: an admin manages accounts, devices, rooms and agent updates;
// a proctor runs exams (watch, lock, notify, alerts) on what admins set up.
const (
	RoleAdmin   = "admin"
	RoleProctor = "proctor"
)

// ValidRole reports whether role is one of the roles above.
func ValidRole(role string) bool { return role == RoleAdmin || role == RoleProctor }

// User is an operator account.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

// Service wraps the database for auth operations.
type Service struct {
	DB  *sql.DB
	Now func() time.Time // overridable in tests
}

func New(db *sql.DB) *Service { return &Service{DB: db, Now: time.Now} }

// CountUsers reports how many operator accounts exist.
func (s *Service) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n)
	return n, err
}

// CreateUser adds an operator account with the given role.
func (s *Service) CreateUser(ctx context.Context, username, password, role string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, errors.New("username is required")
	}
	if !ValidRole(role) {
		return User{}, ErrInvalidRole
	}
	if len(password) < MinPasswordLen {
		return User{}, fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	res, err := s.DB.ExecContext(ctx,
		"INSERT INTO users(username, password_hash, role, created_at) VALUES (?, ?, ?, ?)",
		username, string(hash), role, s.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return User{}, ErrUserExists
		}
		return User{}, err
	}
	id, _ := res.LastInsertId()
	return User{ID: id, Username: username, Role: role}, nil
}

// ListUsers returns all operators.
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, username, role FROM users ORDER BY username COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role); err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, rows.Err()
}

// DeleteUser removes an operator (and their sessions); the last one, and the
// last admin, are kept.
func (s *Service) DeleteUser(ctx context.Context, id int64) (User, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var u User
	if err := tx.QueryRowContext(ctx, "SELECT id, username, role FROM users WHERE id = ?", id).Scan(&u.ID, &u.Username, &u.Role); err != nil {
		return User{}, ErrUserNotFound
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
		return User{}, err
	}
	if n <= 1 {
		return User{}, ErrLastUser
	}
	if err := keepAnAdmin(ctx, tx, u); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id); err != nil {
		return User{}, err
	}
	return u, tx.Commit()
}

// keepAnAdmin refuses to take admin rights from u when u is the only admin.
func keepAnAdmin(ctx context.Context, tx *sql.Tx, u User) error {
	if u.Role != RoleAdmin {
		return nil
	}
	var admins int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE role = ?", RoleAdmin).Scan(&admins); err != nil {
		return err
	}
	if admins <= 1 {
		return ErrLastAdmin
	}
	return nil
}

// SetRole changes an operator's role and returns the account as it was
// before. Demoting the last admin is refused.
func (s *Service) SetRole(ctx context.Context, id int64, role string) (User, error) {
	if !ValidRole(role) {
		return User{}, ErrInvalidRole
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var old User
	if err := tx.QueryRowContext(ctx, "SELECT id, username, role FROM users WHERE id = ?", id).Scan(&old.ID, &old.Username, &old.Role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	}
	if role != RoleAdmin {
		if err := keepAnAdmin(ctx, tx, old); err != nil {
			return User{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET role = ? WHERE id = ?", role, id); err != nil {
		return User{}, err
	}
	return old, tx.Commit()
}

// SetPassword replaces a user's password and ends their existing sessions.
func (s *Service) SetPassword(ctx context.Context, username, password string) error {
	var id int64
	if err := s.DB.QueryRowContext(ctx, "SELECT id FROM users WHERE username = ?", username).Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("user %q not found", username)
		}
		return err
	}
	_, err := s.SetPasswordByID(ctx, id, password)
	return err
}

// SetPasswordByID replaces an operator's password (an operator resetting
// another's) and ends that operator's sessions.
func (s *Service) SetPasswordByID(ctx context.Context, id int64, password string) (User, error) {
	if len(password) < MinPasswordLen {
		return User{}, fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var u User
	if err := tx.QueryRowContext(ctx, "SELECT id, username FROM users WHERE id = ?", id).Scan(&u.ID, &u.Username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", string(hash), id); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", id); err != nil {
		return User{}, err
	}
	return u, tx.Commit()
}

// RenameUser changes an operator's username (e.g. hands the first-run
// "admin" account to a named person). Sessions follow the id, so they stay
// valid. It returns the account as it was before the rename.
func (s *Service) RenameUser(ctx context.Context, id int64, username string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, errors.New("username is required")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var old User
	if err := tx.QueryRowContext(ctx, "SELECT id, username, role FROM users WHERE id = ?", id).Scan(&old.ID, &old.Username, &old.Role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, ErrUserNotFound
		}
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE users SET username = ? WHERE id = ?", username, id); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return User{}, ErrUserExists
		}
		return User{}, err
	}
	return old, tx.Commit()
}

// dummyHash makes Login take the same time whether or not the user exists.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("timing-equaliser"), bcrypt.DefaultCost)

// Login verifies credentials and returns a new session token.
func (s *Service) Login(ctx context.Context, username, password string) (string, User, error) {
	var u User
	var hash string
	err := s.DB.QueryRowContext(ctx,
		"SELECT id, username, role, password_hash FROM users WHERE username = ?", username).
		Scan(&u.ID, &u.Username, &u.Role, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return "", User{}, ErrInvalidCredentials
	}
	if err != nil {
		return "", User{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return "", User{}, ErrInvalidCredentials
	}

	token := NewToken()
	now := s.Now()
	_, err = s.DB.ExecContext(ctx,
		"INSERT INTO sessions(token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)",
		HashToken(token), u.ID, now.Add(SessionTTL).Unix(), now.Unix())
	if err != nil {
		return "", User{}, err
	}
	// Opportunistic cleanup of expired sessions.
	s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", now.Unix())
	return token, u, nil
}

// CheckPassword reports whether password is username's current password,
// without creating a session.
func (s *Service) CheckPassword(ctx context.Context, username, password string) bool {
	var hash string
	if err := s.DB.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE username = ?", username).Scan(&hash); err != nil {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// SessionUser resolves a session token to its user.
func (s *Service) SessionUser(ctx context.Context, token string) (User, error) {
	if token == "" {
		return User{}, ErrInvalidToken
	}
	var u User
	err := s.DB.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.role FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`,
		HashToken(token), s.Now().Unix()).Scan(&u.ID, &u.Username, &u.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrInvalidToken
	}
	return u, err
}

// Logout deletes a session.
func (s *Service) Logout(ctx context.Context, token string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", HashToken(token))
	return err
}

// NormalizeStopCode is the form of a stop code that is stored and hashed: upper
// case, without spaces, dashes and line ends.
func NormalizeStopCode(code string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\r", "", "\n", "").Replace(code))
}
