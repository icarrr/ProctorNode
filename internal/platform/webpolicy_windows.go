//go:build windows

package platform

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var procRefreshPolicyEx = windows.NewLazySystemDLL("userenv.dll").NewProc("RefreshPolicyEx")

// ownFilterBase is the first value name we use in a browser's URL lists. The
// browsers read any numbered value and ignore gaps, so filters the school
// already set (1, 2, 3…) stay in force and are never touched.
const ownFilterBase = 900001

type winWebPolicy struct {
	mu    sync.Mutex
	root  registry.Key
	paths []string // one policy key per browser
}

var systemWebPolicy WebPolicy = &winWebPolicy{
	root:  registry.LOCAL_MACHINE,
	paths: []string{`SOFTWARE\Policies\Google\Chrome`, `SOFTWARE\Policies\Microsoft\Edge`},
}

func (w *winWebPolicy) Set(block, allow []string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := false
	var errs []error
	for _, p := range w.paths {
		for _, l := range []struct {
			name string
			want []string
		}{{"URLAllowlist", allow}, {"URLBlocklist", block}} {
			c, err := setOwnFilters(w.root, p+`\`+l.name, l.want)
			changed = changed || c
			if err != nil {
				errs = append(errs, fmt.Errorf("%s\\%s: %w", p, l.name, err))
			}
		}
	}
	if changed && w.root == registry.LOCAL_MACHINE {
		// Should tell running browsers to reload policies (RP_FORCE = 1), but had no
		// effect on a Windows 11 PC. RefreshBrowserPolicies is what works there;
		// this stays for browsers too old for it.
		procRefreshPolicyEx.Call(1, 1)
	}
	return changed, errors.Join(errs...)
}

// setOwnFilters makes our values under path equal want and reports a change.
func setOwnFilters(root registry.Key, path string, want []string) (changed bool, err error) {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		if len(want) == 0 {
			return false, nil
		}
		k, _, err = registry.CreateKey(root, path, registry.QUERY_VALUE|registry.SET_VALUE)
	}
	if err != nil {
		return false, err
	}
	defer k.Close()

	names, err := k.ReadValueNames(0)
	if err != nil {
		return false, err
	}
	var own []int
	for _, n := range names {
		if i, err := strconv.Atoi(n); err == nil && i >= ownFilterBase {
			own = append(own, i)
		}
	}
	slices.Sort(own)
	var have []string
	for _, i := range own {
		v, _, err := k.GetStringValue(strconv.Itoa(i))
		if err != nil {
			v = "" // wrong type: not ours any more, rewrite it
		}
		have = append(have, v)
	}
	if slices.Equal(have, want) {
		return false, nil
	}
	for _, i := range own {
		if err := k.DeleteValue(strconv.Itoa(i)); err != nil {
			return true, err
		}
	}
	for i, v := range want {
		if err := k.SetStringValue(strconv.Itoa(ownFilterBase+i), v); err != nil {
			return true, err
		}
	}
	if len(want) == 0 && len(names) == len(own) {
		return true, registry.DeleteKey(root, path) // held only our values
	}
	return true, nil
}
