package policy

import (
	"testing"

	"github.com/icarrr/proctornode/internal/protocol"
)

func TestMatches(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"chrome", "chrome.exe", true},
		{"chrome", "Chrome.EXE", true},
		{"chrome", "chrome", true},
		{"chrome", "chromedriver.exe", false},
		{"chrome*", "chromedriver.exe", true},
		{"*.exe", "notepad.exe", true},
		{"teams", "ms-teams.exe", false},
		{"", "anything", false},
	}
	for _, c := range cases {
		if got := Matches(c.pattern, c.name); got != c.want {
			t.Errorf("Matches(%q, %q) = %v", c.pattern, c.name, got)
		}
	}
}

var procs = []protocol.ProcessInfo{
	{PID: 4, Name: "System", User: "NT AUTHORITY\\SYSTEM"},
	{PID: 812, Name: "svchost.exe", User: "NT AUTHORITY\\SYSTEM"},
	{PID: 2001, Name: "explorer.exe", User: "LAB\\student"},
	{PID: 2002, Name: "exam-client.exe", User: "LAB\\student"},
	{PID: 2003, Name: "chrome.exe", User: "LAB\\student"},
	{PID: 2004, Name: "chrome.exe", User: "LAB\\student"}, // duplicate name: one alert
	{PID: 2005, Name: "proctornode-agent.exe", User: "LAB\\student"},
	{PID: 900, Name: "discord.exe", User: "LAB\\admin"},
}

func TestBlocklist(t *testing.T) {
	p := protocol.Policy{ExamID: 1, Mode: protocol.PolicyBlocklist, Apps: DefaultBlocklist}
	got := Evaluate(p, procs, "student")
	if len(got) != 2 || got[0].Name != "chrome.exe" || got[1].Name != "discord.exe" || got[0].Kind != "blocked_app" {
		t.Fatalf("got %+v", got)
	}
}

func TestAllowlistOnlyJudgesSessionUser(t *testing.T) {
	p := protocol.Policy{ExamID: 1, Mode: protocol.PolicyAllowlist, Apps: []string{"exam-client", "explorer"}}
	got := Evaluate(p, procs, "student")
	// System processes, the admin's discord and our own helper are not judged.
	if len(got) != 1 || got[0].Name != "chrome.exe" || got[0].Kind != "unlisted_app" {
		t.Fatalf("got %+v", got)
	}
	if got := Evaluate(p, procs, ""); len(got) != 0 {
		t.Fatalf("unknown session user must judge nothing, got %+v", got)
	}
}

func TestEmptyPolicyAndTracker(t *testing.T) {
	if got := Evaluate(protocol.Policy{}, procs, "student"); got != nil {
		t.Fatalf("empty policy: %+v", got)
	}
	var tr Tracker
	v := []protocol.Violation{{Kind: "blocked_app", Name: "chrome.exe"}}
	if fresh := tr.Update(v); len(fresh) != 1 {
		t.Fatal("first sighting should alert")
	}
	if fresh := tr.Update(v); len(fresh) != 0 {
		t.Fatal("still running: no new alert")
	}
	tr.Update(nil) // closed
	if fresh := tr.Update(v); len(fresh) != 1 {
		t.Fatal("reopened: alert again")
	}
}
