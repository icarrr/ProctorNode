package auth

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/database"
)

func newService(t *testing.T) *Service {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db)
}

func TestLoginAndSession(t *testing.T) {
	ctx := context.Background()
	s := newService(t)

	if _, err := s.CreateUser(ctx, "admin", "short"); err == nil {
		t.Fatal("expected short password to be rejected")
	}
	if _, err := s.CreateUser(ctx, "admin", "correct-horse"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "admin", "correct-horse"); !errors.Is(err, ErrUserExists) {
		t.Fatalf("duplicate user: got %v", err)
	}

	if _, _, err := s.Login(ctx, "admin", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: got %v", err)
	}
	if _, _, err := s.Login(ctx, "nobody", "whatever1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user: got %v", err)
	}

	token, u, err := s.Login(ctx, "admin", "correct-horse")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.SessionUser(ctx, token)
	if err != nil || got.Username != "admin" || got.ID != u.ID {
		t.Fatalf("SessionUser = %+v, %v", got, err)
	}

	// Expired session.
	s.Now = func() time.Time { return time.Now().Add(SessionTTL + time.Minute) }
	if _, err := s.SessionUser(ctx, token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired session: got %v", err)
	}
	s.Now = time.Now

	if err := s.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("after logout: got %v", err)
	}
}

func TestSetPasswordEndsSessions(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	s.CreateUser(ctx, "op", "password-1")
	token, _, _ := s.Login(ctx, "op", "password-1")

	if err := s.SetPassword(ctx, "op", "password-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, token); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("old session should be invalid after password change")
	}
	if _, _, err := s.Login(ctx, "op", "password-2"); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollmentTokens(t *testing.T) {
	ctx := context.Background()
	s := newService(t)

	tok, rec, err := s.CreateEnrollmentToken(ctx, "Room A", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UseEnrollmentToken(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if err := s.UseEnrollmentToken(ctx, tok); err != nil {
		t.Fatal("token should be reusable:", err)
	}
	if err := s.UseEnrollmentToken(ctx, "bogus"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("bogus token: got %v", err)
	}

	list, _ := s.ListEnrollmentTokens(ctx)
	if len(list) != 1 || list[0].Uses != 2 {
		t.Fatalf("list = %+v", list)
	}

	// Expiry.
	s.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := s.UseEnrollmentToken(ctx, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token: got %v", err)
	}
	s.Now = time.Now

	// Revocation.
	if err := s.RevokeEnrollmentToken(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.UseEnrollmentToken(ctx, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("revoked token: got %v", err)
	}
}

func TestTokenMatches(t *testing.T) {
	tok := NewToken()
	if !TokenMatches(tok, HashToken(tok)) {
		t.Fatal("token should match its hash")
	}
	if TokenMatches(tok+"x", HashToken(tok)) {
		t.Fatal("different token should not match")
	}
}
