package server

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/auth"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/protocol"
)

// proctor creates a proctor account and returns a harness signed in as it,
// sharing h's server.
func (h *harness) proctor(t *testing.T, name string) (*harness, auth.User) {
	t.Helper()
	u, err := h.srv.Auth.CreateUser(context.Background(), name, "password-1", auth.RoleProctor)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	p := &harness{t: t, srv: h.srv, ts: h.ts, c: &http.Client{Jar: jar}}
	if code := p.do("POST", "/api/login", map[string]string{"username": name, "password": "password-1"}, nil); code != 200 {
		t.Fatalf("proctor login: %d", code)
	}
	return p, u
}

func TestAdminOnlyRoutes(t *testing.T) {
	h := newHarness(t)
	h.login()
	p, _ := h.proctor(t, "pat")
	ctx := context.Background()

	var me auth.User
	if p.do("GET", "/api/me", nil, &me); me.Role != auth.RoleProctor {
		t.Fatalf("proctor /api/me: %+v", me)
	}
	if h.do("GET", "/api/me", nil, &me); me.Role != auth.RoleAdmin {
		t.Fatalf("admin /api/me: %+v", me)
	}

	newbie, _ := h.srv.Auth.CreateUser(ctx, "newbie", "password-1", auth.RoleProctor)
	d1, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "m1", Hostname: "m1"})
	d2, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "m2", Hostname: "m2"})
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room A")
	f := h.upload(t, "paper.pdf", "questions")
	var e exam.Exam
	if code := h.do("POST", "/api/exams", map[string]any{"name": "Quiz", "room_id": room.ID}, &e); code != http.StatusCreated {
		t.Fatalf("create exam: %d", code)
	}

	// In order: an admin call can depend on an earlier one (block, then unblock).
	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/users", nil},
		{"POST", "/api/users", map[string]string{"username": "fresh", "password": "password-1"}},
		{"PATCH", "/api/users/" + itoa(newbie.ID), map[string]string{"role": "admin"}},
		{"POST", "/api/users/" + itoa(newbie.ID) + "/password", map[string]string{"password": "password-2"}},
		{"DELETE", "/api/users/" + itoa(newbie.ID), nil},
		{"PATCH", "/api/devices/" + d1, deviceUpdate{Name: "PC-1"}},
		{"POST", "/api/devices/" + d1 + "/approve", deviceUpdate{Name: "PC-1"}},
		{"POST", "/api/actions", map[string]any{"action": "update_agent", "device_ids": []string{d1}}},
		{"POST", "/api/devices/" + d2 + "/block", nil},
		{"GET", "/api/blocked-machines", nil},
		{"DELETE", "/api/blocked-machines/m2", nil},
		{"DELETE", "/api/devices/" + d1, nil},
		{"POST", "/api/rooms", map[string]string{"name": "Room B"}},
		{"PATCH", "/api/rooms/" + itoa(room.ID), map[string]string{"name": "Room A2"}},
		{"DELETE", "/api/files/" + itoa(f.ID), nil},
		{"DELETE", "/api/exams/" + itoa(e.ID), nil},
		{"DELETE", "/api/rooms/" + itoa(room.ID), nil},
	}
	for _, r := range routes {
		if code := p.do(r.method, r.path, r.body, nil); code != http.StatusForbidden {
			t.Errorf("proctor %s %s: %d, want 403", r.method, r.path, code)
		}
		if code := h.do(r.method, r.path, r.body, nil); code/100 != 2 {
			t.Errorf("admin %s %s: %d, want 2xx", r.method, r.path, code)
		}
	}

	var fresh auth.User
	users, _ := h.srv.Auth.ListUsers(ctx)
	for _, u := range users {
		if u.Username == "fresh" {
			fresh = u
		}
	}
	if fresh.Role != auth.RoleProctor {
		t.Fatalf("POST /api/users without a role: %+v, want a proctor", fresh)
	}
	roles, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionSetRole})
	if len(roles) != 1 || roles[0].Target != "newbie" || roles[0].Detail != "role proctor → admin" || roles[0].Actor != "admin" {
		t.Fatalf("SET_ROLE audit: %+v", roles)
	}
	created, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionCreateUser})
	if len(created) != 1 || created[0].Detail != "role proctor" {
		t.Fatalf("CREATE_USER audit: %+v", created)
	}
}

func TestRoleChangeGuards(t *testing.T) {
	h := newHarness(t)
	h.login()
	_, pat := h.proctor(t, "pat")
	var me auth.User
	h.do("GET", "/api/me", nil, &me)

	if code := h.do("PATCH", "/api/users/"+itoa(me.ID), map[string]string{"role": "proctor"}, nil); code != http.StatusBadRequest {
		t.Fatalf("demote yourself (the last admin): %d", code)
	}
	if code := h.do("PATCH", "/api/users/"+itoa(pat.ID), map[string]string{"role": "root"}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown role: %d", code)
	}
	var got auth.User
	if code := h.do("PATCH", "/api/users/"+itoa(pat.ID), map[string]string{"role": "admin", "username": "patricia"}, &got); code != 200 ||
		got.Role != auth.RoleAdmin || got.Username != "patricia" {
		t.Fatalf("promote and rename: %d %+v", code, got)
	}
}

func TestProctorRunsTheExam(t *testing.T) {
	h := newHarness(t)
	h.login()
	p, _ := h.proctor(t, "pat")
	ctx := context.Background()
	room, _ := h.srv.Devices.CreateRoom(ctx, "Room A")
	reply := func(c protocol.Command) *protocol.Result {
		r := protocol.ResultOK(protocol.LockResult{Applied: true})
		return &r
	}
	pc := h.connectAgent(t, "pc-1", protocol.Capabilities{Lock: true, Notify: true, Processes: true}, true, reply)
	h.srv.Devices.Update(ctx, pc.id, "PC-001", &room.ID, true)

	for _, action := range []string{"lock", "unlock", "keep_awake", "allow_sleep"} {
		if code := p.do("POST", "/api/actions", map[string]any{"action": action, "device_ids": []string{pc.id}}, nil); code != 200 {
			t.Errorf("proctor %s: %d", action, code)
		}
	}
	if code := p.do("POST", "/api/actions", map[string]any{"action": "notify", "message": "10 minutes left", "device_ids": []string{pc.id}}, nil); code != 200 {
		t.Errorf("proctor notify: %d", code)
	}

	var e exam.Exam
	if code := p.do("POST", "/api/exams", map[string]any{"name": "Quiz", "room_id": room.ID}, &e); code != http.StatusCreated {
		t.Fatalf("proctor create exam: %d", code)
	}
	for _, to := range []string{exam.Ready, exam.Running} {
		if code := p.do("POST", "/api/exams/"+itoa(e.ID)+"/transition", map[string]string{"to": to}, nil); code != 200 {
			t.Fatalf("proctor transition to %s: %d", to, code)
		}
	}
	pc.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventPolicyViolation,
		protocol.Violation{ExamID: e.ID, Kind: "blocked_app", Name: "chrome.exe"}))
	var alerts []exam.Alert
	waitUntil(t, "alert", func() bool {
		p.do("GET", "/api/alerts/open", nil, &alerts)
		return len(alerts) == 1
	})
	var acked exam.Alert
	if code := p.do("POST", "/api/alerts/"+itoa(alerts[0].ID)+"/ack", nil, &acked); code != 200 || acked.AcknowledgedBy != "pat" {
		t.Fatalf("proctor ack: %d %+v", code, acked)
	}
}
