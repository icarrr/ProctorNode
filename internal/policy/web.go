package policy

import (
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/icarrr/proctornode/internal/protocol"
)

var allSites = []string{"http://*", "https://*"} // not "*", which also covers local files

var plainHost = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// WebFilters turns a running exam's website rules into Chrome/Edge URL filters
// for their URLBlocklist and URLAllowlist policies. The console stays reachable.
// skipped lists the entries those browsers cannot express. Everything is empty
// when nothing is enforced.
//
// Filter format: "example.com" includes subdomains, ".example.com" is that host
// only (https://support.google.com/chrome/a/answer/9942583).
func WebFilters(p protocol.Policy, consoleHost string) (block, allow, skipped []string) {
	if p.ExamID == 0 || !p.Active {
		return nil, nil, nil
	}
	var listed []string
	for _, u := range p.URLs {
		h := strings.ToLower(strings.TrimSpace(u))
		sub, wild := strings.CutPrefix(h, "*.")
		switch {
		case h == "":
		case h == "*":
			listed = append(listed, allSites...)
		case wild && plainHost.MatchString(sub):
			listed = append(listed, sub) // also allows/blocks the bare domain
		case net.ParseIP(h) != nil:
			listed = append(listed, hostFilter(h))
		case plainHost.MatchString(h):
			listed = append(listed, "."+h)
		default:
			skipped = append(skipped, u)
		}
	}
	if p.Mode == protocol.PolicyAllowlist {
		block, allow = allSites, listed
	} else {
		block = listed
	}
	if len(block) > 0 && consoleHost != "" {
		allow = append(allow, hostFilter(consoleHost))
	}
	return block, allow, skipped
}

func hostFilter(h string) string {
	if strings.Contains(h, ":") { // IPv6
		return "[" + h + "]"
	}
	return h
}

// A window title of Chrome or Edge whose tab title starts with a host name.
// Edge adds a translated "and 3 more pages" and the profile name.
var hostTitle = regexp.MustCompile(`^([\p{L}\p{N}_-]+(?:\.[\p{L}\p{N}_-]+)+)(?::\d+)?(?:/\S*)? ` +
	`(?:- Google Chrome\b|(?:\D+\d+\D+ )?- (?:.+ - )?Microsoft Edge$)`)

// BlockedPageHost returns the host when a browser window's title says its tab
// shows no real page: Chromium titles its own error pages, "blocked by your
// organization" included, with just the host name. "" for any other title.
// Other load errors look the same, so check the host with EvaluateSites.
func BlockedPageHost(title string) string {
	m := hostTitle.FindStringSubmatch(strings.ReplaceAll(title, "\u200b", "")) // Edge has a zero-width space
	if m == nil {
		return ""
	}
	h := strings.ToLower(m[1])
	if tld := h[strings.LastIndexByte(h, '.')+1:]; net.ParseIP(h) == nil && strings.Trim(tld, "0123456789") == "" {
		return "" // "3.14"
	}
	return h
}

// EvaluateSites returns a violation for each host the exam's website rules
// block, by the same filters the browsers get from WebFilters.
func EvaluateSites(p protocol.Policy, hosts []string, consoleHost string) []protocol.Violation {
	block, allow, _ := WebFilters(p, consoleHost)
	kind := "blocked_url"
	if p.Mode == protocol.PolicyAllowlist {
		kind = "unlisted_url"
	}
	var out []protocol.Violation
	for _, h := range hosts {
		if matchesFilter(block, h) && !matchesFilter(allow, h) {
			out = append(out, protocol.Violation{ExamID: p.ExamID, Kind: kind, Name: h, Detail: "Site blocked"})
		}
	}
	return out
}

func matchesFilter(filters []string, host string) bool {
	for _, f := range filters {
		exact, isExact := strings.CutPrefix(f, ".")
		if slices.Contains(allSites, f) || host == exact || !isExact && strings.HasSuffix(host, "."+f) {
			return true
		}
	}
	return false
}
