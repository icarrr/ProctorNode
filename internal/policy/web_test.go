package policy

import (
	"slices"
	"testing"

	"github.com/icarrr/proctornode/internal/protocol"
)

func TestWebFilters(t *testing.T) {
	all := []string{"http://*", "https://*"}
	urls := []string{"*.ut.ac.id", " Bit.ly ", "192.168.100.76", "", "a*b.com", "https://x.com/path"}
	bad := []string{"a*b.com", "https://x.com/path"}
	cases := []struct {
		name                  string
		p                     protocol.Policy
		block, allow, skipped []string
	}{
		{"allow-list", protocol.Policy{ExamID: 1, Active: true, Mode: protocol.PolicyAllowlist, URLs: urls},
			all, []string{"ut.ac.id", ".bit.ly", "192.168.100.76", "10.0.0.5"}, bad},
		{"allow-list without sites blocks all but the console", protocol.Policy{ExamID: 1, Active: true, Mode: protocol.PolicyAllowlist},
			all, []string{"10.0.0.5"}, nil},
		{"allow-list with *", protocol.Policy{ExamID: 1, Active: true, Mode: protocol.PolicyAllowlist, URLs: []string{"*"}},
			all, []string{"http://*", "https://*", "10.0.0.5"}, nil},
		{"block-list", protocol.Policy{ExamID: 1, Active: true, Mode: protocol.PolicyBlocklist, URLs: urls},
			[]string{"ut.ac.id", ".bit.ly", "192.168.100.76"}, []string{"10.0.0.5"}, bad},
		{"block-list without sites", protocol.Policy{ExamID: 1, Active: true, Mode: protocol.PolicyBlocklist}, nil, nil, nil},
		{"exam not running", protocol.Policy{ExamID: 1, Mode: protocol.PolicyAllowlist, URLs: urls}, nil, nil, nil},
		{"no exam", protocol.Policy{}, nil, nil, nil},
	}
	for _, c := range cases {
		block, allow, skipped := WebFilters(c.p, "10.0.0.5")
		if !slices.Equal(block, c.block) || !slices.Equal(allow, c.allow) || !slices.Equal(skipped, c.skipped) {
			t.Errorf("%s: block=%q allow=%q skipped=%q", c.name, block, allow, skipped)
		}
	}
}

func TestBlockedPageHost(t *testing.T) {
	for title, want := range map[string]string{
		"www.google.com - Google Chrome":                                    "www.google.com",
		"www.google.com - Google Chrome (Incognito)":                        "www.google.com",
		"WWW.Google.com - Google Chrome - Student":                          "www.google.com",
		"chat.example.com:8443/a?b=c - Google Chrome":                       "chat.example.com",
		"10.0.0.9 - Google Chrome":                                          "10.0.0.9",
		"www.google.com - Personal - Microsoft\u200b Edge":                  "www.google.com",
		"www.google.com - Microsoft Edge":                                   "www.google.com",
		"www.google.com and 3 more pages - Personal - Microsoft\u200b Edge": "www.google.com",
		"www.google.com dan 3 halaman lainnya - Pribadi - Microsoft Edge":   "www.google.com",
		"New Tab - Google Chrome":                                           "",
		"Google - Google Chrome":                                            "",
		"Booking.com | Official site - Google Chrome":                       "",
		"notes.txt - Notepad":                                               "",
		"www.google.com":                                                    "",
		"":                                                                  "",
	} {
		if got := BlockedPageHost(title); got != want {
			t.Errorf("BlockedPageHost(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestEvaluateSites(t *testing.T) {
	hosts := []string{"www.google.com", "elearning.ut.ac.id", "bit.ly", "x.bit.ly", "10.0.0.5"}
	names := func(mode string, active bool) []string {
		var out []string
		for _, v := range EvaluateSites(protocol.Policy{ExamID: 3, Active: active, Mode: mode, URLs: []string{"*.ut.ac.id", "bit.ly"}}, hosts, "10.0.0.5") {
			if v.ExamID != 3 {
				t.Errorf("exam id: %+v", v)
			}
			out = append(out, v.Kind+" "+v.Name)
		}
		return out
	}
	if got := names(protocol.PolicyAllowlist, true); !slices.Equal(got, []string{"unlisted_url www.google.com", "unlisted_url x.bit.ly"}) {
		t.Errorf("allow-list: %q", got)
	}
	if got := names(protocol.PolicyBlocklist, true); !slices.Equal(got, []string{"blocked_url elearning.ut.ac.id", "blocked_url bit.ly"}) {
		t.Errorf("block-list: %q", got)
	}
	if got := names(protocol.PolicyAllowlist, false); got != nil {
		t.Errorf("exam not running: %q", got)
	}
}
