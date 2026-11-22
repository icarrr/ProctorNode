package platform

import "testing"

func TestKeyTablesCoverTheSameKeys(t *testing.T) {
	if len(vkByCode) != len(keysymByCode) {
		t.Fatalf("tables differ in size: vk=%d keysym=%d", len(vkByCode), len(keysymByCode))
	}
	for code := range vkByCode {
		if _, ok := keysymByCode[code]; !ok {
			t.Errorf("%s missing from keysym table", code)
		}
	}
	// Spot checks against the published values.
	checks := []struct {
		code   string
		vk     uint16
		keysym uint32
	}{
		{"KeyA", 0x41, 0x61}, {"KeyZ", 0x5A, 0x7a}, {"Digit0", 0x30, 0x30}, {"F12", 0x7B, 0xffc9},
		{"Enter", 0x0D, 0xff0d}, {"Numpad7", 0x67, 0xffb7}, {"ArrowDown", 0x28, 0xff54},
	}
	for _, c := range checks {
		if vkByCode[c.code].vk != c.vk || keysymByCode[c.code] != c.keysym {
			t.Errorf("%s: vk=%#x keysym=%#x", c.code, vkByCode[c.code].vk, keysymByCode[c.code])
		}
	}
	if !vkByCode["ArrowLeft"].extended || vkByCode["KeyA"].extended {
		t.Error("extended flags wrong")
	}
}
