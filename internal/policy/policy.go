// Package policy evaluates an exam's application rules against running
// processes (PRD §15). The agent runs it every few seconds; violations become
// console alerts. Nothing is ever killed.
package policy

import (
	"path"
	"sort"
	"strings"

	"github.com/icarrr/proctornode/internal/protocol"
)

// DefaultBlocklist is offered when creating an exam: common browsers,
// messengers and remote-access tools.
var DefaultBlocklist = []string{
	"chrome", "msedge", "firefox", "opera", "brave", "vivaldi",
	"discord", "teams", "ms-teams", "slack", "whatsapp", "telegram", "signal",
	"zoom", "skype", "anydesk", "teamviewer", "rustdesk",
}

// Matches reports whether a process name matches a pattern: a
// case-insensitive glob, where a pattern without an extension also matches
// the name with ".exe" stripped.
func Matches(pattern, name string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	n := strings.ToLower(name)
	if p == "" {
		return false
	}
	if ok, _ := path.Match(p, n); ok {
		return true
	}
	if base, found := strings.CutSuffix(n, ".exe"); found {
		ok, _ := path.Match(p, base)
		return ok
	}
	return false
}

func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if Matches(p, name) {
			return true
		}
	}
	return false
}

// sameUser compares account names, ignoring a DOMAIN\ prefix and case.
func sameUser(a, b string) bool {
	trim := func(s string) string {
		if i := strings.LastIndexByte(s, '\\'); i >= 0 {
			s = s[i+1:]
		}
		return strings.ToLower(s)
	}
	return a != "" && b != "" && trim(a) == trim(b)
}

// Evaluate returns at most one violation per offending process name.
//
// Blocklist: any process matching a pattern, whoever runs it.
// Allowlist: only processes owned by sessionUser are judged, so system
// services never trigger alerts; with no known session user nothing is
// judged.
func Evaluate(p protocol.Policy, procs []protocol.ProcessInfo, sessionUser string) []protocol.Violation {
	if p.ExamID == 0 || len(p.Apps) == 0 && p.Mode != protocol.PolicyAllowlist {
		return nil
	}
	seen := map[string]bool{}
	var out []protocol.Violation
	for _, pr := range procs {
		key := strings.ToLower(pr.Name)
		if key == "" || seen[key] {
			continue
		}
		var kind string
		switch p.Mode {
		case protocol.PolicyAllowlist:
			if sameUser(pr.User, sessionUser) && !matchesAny(p.Apps, pr.Name) && !isHelper(pr.Name) {
				kind = "unlisted_app"
			}
		default:
			if matchesAny(p.Apps, pr.Name) {
				kind = "blocked_app"
			}
		}
		if kind == "" {
			continue
		}
		seen[key] = true
		out = append(out, protocol.Violation{ExamID: p.ExamID, Kind: kind, Name: pr.Name,
			Detail: "pid " + itoa(pr.PID) + ", user " + pr.User})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// isHelper exempts our own session helper from allowlist checks.
func isHelper(name string) bool {
	return Matches("proctornode-agent*", name)
}

func itoa(n int32) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// Tracker turns repeated evaluations into "new violation" events: a process
// alerts once while it keeps running, and again if it is closed and reopened.
type Tracker struct {
	active map[string]bool
}

// Update returns the violations not present in the previous evaluation.
func (t *Tracker) Update(current []protocol.Violation) []protocol.Violation {
	next := make(map[string]bool, len(current))
	var fresh []protocol.Violation
	for _, v := range current {
		key := v.Kind + "|" + strings.ToLower(v.Name)
		next[key] = true
		if !t.active[key] {
			fresh = append(fresh, v)
		}
	}
	t.active = next
	return fresh
}

// Reset forgets past violations (new exam or policy change).
func (t *Tracker) Reset() { t.active = nil }
