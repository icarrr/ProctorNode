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

	if _, err := s.CreateUser(ctx, "admin", "short", RoleAdmin); err == nil {
		t.Fatal("expected short password to be rejected")
	}
	if _, err := s.CreateUser(ctx, "admin", "correct-horse", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "admin", "correct-horse", RoleAdmin); !errors.Is(err, ErrUserExists) {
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
	s.CreateUser(ctx, "op", "password-1", RoleAdmin)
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

func TestRenameUserKeepsSessions(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	admin, _ := s.CreateUser(ctx, "admin", "password-1", RoleAdmin)
	s.CreateUser(ctx, "sari", "password-1", RoleAdmin)
	token, _, _ := s.Login(ctx, "admin", "password-1")

	old, err := s.RenameUser(ctx, admin.ID, "  budi ")
	if err != nil || old.Username != "admin" {
		t.Fatalf("rename: %+v %v", old, err)
	}
	if u, err := s.SessionUser(ctx, token); err != nil || u.Username != "budi" {
		t.Fatalf("session after rename: %+v %v", u, err)
	}
	if _, _, err := s.Login(ctx, "budi", "password-1"); err != nil {
		t.Fatalf("login with new name: %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", "password-1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old name should no longer log in: %v", err)
	}
	if _, err := s.RenameUser(ctx, admin.ID, "sari"); !errors.Is(err, ErrUserExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.RenameUser(ctx, admin.ID, " "); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := s.RenameUser(ctx, 999, "x"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestSetPasswordByIDEndsTargetSessions(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	s.CreateUser(ctx, "budi", "password-1", RoleAdmin)
	sari, _ := s.CreateUser(ctx, "sari", "password-1", RoleAdmin)
	mine, _, _ := s.Login(ctx, "budi", "password-1")
	hers, _, _ := s.Login(ctx, "sari", "password-1")

	if u, err := s.SetPasswordByID(ctx, sari.ID, "password-2"); err != nil || u.Username != "sari" {
		t.Fatalf("reset: %+v %v", u, err)
	}
	if _, err := s.SessionUser(ctx, hers); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("target's session should end")
	}
	if _, err := s.SessionUser(ctx, mine); err != nil {
		t.Fatal("other operators stay signed in")
	}
	if _, err := s.SetPasswordByID(ctx, sari.ID, "short"); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := s.SetPasswordByID(ctx, 999, "password-3"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("missing: %v", err)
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

func TestRolesKeepAnAdmin(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	admin, _ := s.CreateUser(ctx, "admin", "password-1", RoleAdmin)
	pat, err := s.CreateUser(ctx, "pat", "password-1", RoleProctor)
	if err != nil || pat.Role != RoleProctor {
		t.Fatalf("create proctor: %+v %v", pat, err)
	}
	if _, err := s.CreateUser(ctx, "x", "password-1", "root"); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("bad role: %v", err)
	}
	if _, err := s.SetRole(ctx, admin.ID, RoleProctor); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin: %v", err)
	}
	if _, err := s.DeleteUser(ctx, admin.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete last admin: %v", err)
	}
	if old, err := s.SetRole(ctx, pat.ID, RoleAdmin); err != nil || old.Role != RoleProctor {
		t.Fatalf("promote: %+v %v", old, err)
	}
	if _, err := s.SetRole(ctx, admin.ID, RoleProctor); err != nil {
		t.Fatalf("demote with another admin left: %v", err)
	}
	token, _, _ := s.Login(ctx, "admin", "password-1")
	if u, _ := s.SessionUser(ctx, token); u.Role != RoleProctor {
		t.Fatalf("session role: %+v", u)
	}
}
