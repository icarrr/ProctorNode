//go:build windows

package platform

import (
	"errors"
	"slices"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// Runs against a scratch key in HKCU, never the real policy keys.
func TestWebPolicyKeepsForeignFilters(t *testing.T) {
	const base = `Software\ProctorNodeTest`
	clean := func() {
		for _, p := range []string{`\URLBlocklist`, `\URLAllowlist`, ``} {
			registry.DeleteKey(registry.CURRENT_USER, base+p)
		}
	}
	clean()
	t.Cleanup(clean)
	k, _, err := registry.CreateKey(registry.CURRENT_USER, base+`\URLBlocklist`, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if err := k.SetStringValue("1", "school.example"); err != nil {
		t.Fatal(err)
	}
	names := func() []string {
		n, err := k.ReadValueNames(0)
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(n)
		return n
	}

	w := &winWebPolicy{root: registry.CURRENT_USER, paths: []string{base}}
	if _, err := w.Set([]string{"http://*", "https://*"}, []string{"ut.ac.id"}); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"1", "900001", "900002"}) {
		t.Fatalf("after set: %v", got)
	}
	if _, err := w.Set([]string{"x.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := k.GetStringValue("900001"); v != "x.com" || len(names()) != 2 {
		t.Fatalf("after replace: %q %v", v, names())
	}
	if _, err := w.Set(nil, nil); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := k.GetStringValue("1"); v != "school.example" || len(names()) != 1 {
		t.Fatalf("after clear: %q %v", v, names())
	}
	if _, err := registry.OpenKey(registry.CURRENT_USER, base+`\URLAllowlist`, registry.QUERY_VALUE); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("empty allow-list key left behind: %v", err)
	}
}
