// Package auth handles operator accounts, browser sessions, enrollment tokens
// and device tokens. Secrets are never stored in plain text: passwords use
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

// User is an operator account.
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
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

// CreateUser adds an operator account.
func (s *Service) CreateUser(ctx context.Context, username, password string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, errors.New("username is required")
	}
	if len(password) < MinPasswordLen {
		return User{}, fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	res, err := s.DB.ExecContext(ctx,
		"INSERT INTO users(username, password_hash, created_at) VALUES (?, ?, ?)",
		username, string(hash), s.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return User{}, ErrUserExists
		}
		return User{}, err
	}
	id, _ := res.LastInsertId()
	return User{ID: id, Username: username}, nil
}

// ListUsers returns all operators.
func (s *Service) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT id, username FROM users ORDER BY username COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username); err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, rows.Err()
}

// DeleteUser removes an operator (and their sessions); the last one is kept.
func (s *Service) DeleteUser(ctx context.Context, id int64) (User, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	var u User
	if err := tx.QueryRowContext(ctx, "SELECT id, username FROM users WHERE id = ?", id).Scan(&u.ID, &u.Username); err != nil {
		return User{}, ErrUserNotFound
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
		return User{}, err
	}
	if n <= 1 {
		return User{}, ErrLastUser
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id); err != nil {
		return User{}, err
	}
	return u, tx.Commit()
}

// SetPassword replaces a user's password and ends their existing sessions.
func (s *Service) SetPassword(ctx context.Context, username, password string) error {
	if len(password) < MinPasswordLen {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE username = ?", string(hash), username)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("user %q not found", username)
	}
	_, err = s.DB.ExecContext(ctx,
		"DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)", username)
	return err
}

// dummyHash makes Login take the same time whether or not the user exists.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("timing-equaliser"), bcrypt.DefaultCost)

// Login verifies credentials and returns a new session token.
func (s *Service) Login(ctx context.Context, username, password string) (string, User, error) {
	var u User
	var hash string
	err := s.DB.QueryRowContext(ctx,
		"SELECT id, username, password_hash FROM users WHERE username = ?", username).
		Scan(&u.ID, &u.Username, &hash)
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
		SELECT u.id, u.username FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`,
		HashToken(token), s.Now().Unix()).Scan(&u.ID, &u.Username)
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

// Enrollment tokens ----------------------------------------------------------

// EnrollmentToken is the stored (non-secret) view of an enrollment token.
type EnrollmentToken struct {
	ID        int64  `json:"id"`
	Label     string `json:"label"`
	ExpiresAt *int64 `json:"expires_at"`
	Revoked   bool   `json:"revoked"`
	Uses      int    `json:"uses"`
	CreatedAt int64  `json:"created_at"`
}

// CreateEnrollmentToken returns the plain token (shown once) and its record.
// ttl <= 0 means it never expires.
func (s *Service) CreateEnrollmentToken(ctx context.Context, label string, ttl time.Duration) (string, EnrollmentToken, error) {
	token := NewToken()
	now := s.Now()
	t := EnrollmentToken{Label: strings.TrimSpace(label), CreatedAt: now.Unix()}
	if ttl > 0 {
		exp := now.Add(ttl).Unix()
		t.ExpiresAt = &exp
	}
	res, err := s.DB.ExecContext(ctx,
		"INSERT INTO enrollment_tokens(token_hash, label, expires_at, created_at) VALUES (?, ?, ?, ?)",
		HashToken(token), t.Label, t.ExpiresAt, t.CreatedAt)
	if err != nil {
		return "", t, err
	}
	t.ID, _ = res.LastInsertId()
	return token, t, nil
}

// UseEnrollmentToken validates a token and increments its use count.
func (s *Service) UseEnrollmentToken(ctx context.Context, token string) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE enrollment_tokens SET uses = uses + 1
		WHERE token_hash = ? AND revoked = 0 AND (expires_at IS NULL OR expires_at > ?)`,
		HashToken(token), s.Now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInvalidToken
	}
	return nil
}

// CheckEnrollmentToken reports whether a token is currently valid, without
// counting a use, and returns its label.
func (s *Service) CheckEnrollmentToken(ctx context.Context, token string) (string, error) {
	var label string
	err := s.DB.QueryRowContext(ctx, `
		SELECT label FROM enrollment_tokens
		WHERE token_hash = ? AND revoked = 0 AND (expires_at IS NULL OR expires_at > ?)`,
		HashToken(token), s.Now().Unix()).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidToken
	}
	return label, err
}

// ListEnrollmentTokens returns all tokens, newest first.
func (s *Service) ListEnrollmentTokens(ctx context.Context) ([]EnrollmentToken, error) {
	rows, err := s.DB.QueryContext(ctx,
		"SELECT id, label, expires_at, revoked, uses, created_at FROM enrollment_tokens ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []EnrollmentToken{}
	for rows.Next() {
		var t EnrollmentToken
		if err := rows.Scan(&t.ID, &t.Label, &t.ExpiresAt, &t.Revoked, &t.Uses, &t.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

// RevokeEnrollmentToken disables a token. Devices already enrolled keep working.
func (s *Service) RevokeEnrollmentToken(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, "UPDATE enrollment_tokens SET revoked = 1 WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
