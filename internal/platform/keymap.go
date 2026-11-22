package platform

// Key tables map browser KeyboardEvent.code values (physical key positions)
// to Windows virtual-key codes and X11 keysyms. Mapping physical positions
// means the client's own keyboard layout decides the resulting character.

// vkCode is a Windows virtual-key code plus whether it needs the
// KEYEVENTF_EXTENDEDKEY flag.
type vkCode struct {
	vk       uint16
	extended bool
}

var vkByCode = buildVK()
var keysymByCode = buildKeysym()

func buildVK() map[string]vkCode {
	m := map[string]vkCode{
		"Enter": {0x0D, false}, "Escape": {0x1B, false}, "Backspace": {0x08, false}, "Tab": {0x09, false},
		"Space": {0x20, false}, "CapsLock": {0x14, false},
		"ArrowLeft": {0x25, true}, "ArrowUp": {0x26, true}, "ArrowRight": {0x27, true}, "ArrowDown": {0x28, true},
		"Insert": {0x2D, true}, "Delete": {0x2E, true}, "Home": {0x24, true}, "End": {0x23, true},
		"PageUp": {0x21, true}, "PageDown": {0x22, true},
		"ShiftLeft": {0xA0, false}, "ShiftRight": {0xA1, false},
		"ControlLeft": {0xA2, false}, "ControlRight": {0xA3, true},
		"AltLeft": {0xA4, false}, "AltRight": {0xA5, true},
		"MetaLeft": {0x5B, true}, "MetaRight": {0x5C, true}, "ContextMenu": {0x5D, true},
		"PrintScreen": {0x2C, true},
		"Minus":       {0xBD, false}, "Equal": {0xBB, false}, "BracketLeft": {0xDB, false}, "BracketRight": {0xDD, false},
		"Backslash": {0xDC, false}, "Semicolon": {0xBA, false}, "Quote": {0xDE, false}, "Backquote": {0xC0, false},
		"Comma": {0xBC, false}, "Period": {0xBE, false}, "Slash": {0xBF, false}, "IntlBackslash": {0xE2, false},
		"NumpadAdd": {0x6B, false}, "NumpadSubtract": {0x6D, false}, "NumpadMultiply": {0x6A, false},
		"NumpadDivide": {0x6F, true}, "NumpadDecimal": {0x6E, false}, "NumpadEnter": {0x0D, true}, "NumLock": {0x90, true},
	}
	for c := 'A'; c <= 'Z'; c++ {
		m["Key"+string(c)] = vkCode{uint16(c), false}
	}
	for d := '0'; d <= '9'; d++ {
		m["Digit"+string(d)] = vkCode{uint16(d), false}
		m["Numpad"+string(d)] = vkCode{uint16(0x60 + d - '0'), false}
	}
	for i := 1; i <= 12; i++ {
		m["F"+itoa(i)] = vkCode{uint16(0x70 + i - 1), false}
	}
	return m
}

func buildKeysym() map[string]uint32 {
	m := map[string]uint32{
		"Enter": 0xff0d, "Escape": 0xff1b, "Backspace": 0xff08, "Tab": 0xff09, "Space": 0x20, "CapsLock": 0xffe5,
		"ArrowLeft": 0xff51, "ArrowUp": 0xff52, "ArrowRight": 0xff53, "ArrowDown": 0xff54,
		"Insert": 0xff63, "Delete": 0xffff, "Home": 0xff50, "End": 0xff57, "PageUp": 0xff55, "PageDown": 0xff56,
		"ShiftLeft": 0xffe1, "ShiftRight": 0xffe2, "ControlLeft": 0xffe3, "ControlRight": 0xffe4,
		"AltLeft": 0xffe9, "AltRight": 0xffea, "MetaLeft": 0xffeb, "MetaRight": 0xffec, "ContextMenu": 0xff67,
		"PrintScreen": 0xff61,
		"Minus":       0x2d, "Equal": 0x3d, "BracketLeft": 0x5b, "BracketRight": 0x5d, "Backslash": 0x5c,
		"Semicolon": 0x3b, "Quote": 0x27, "Backquote": 0x60, "Comma": 0x2c, "Period": 0x2e, "Slash": 0x2f,
		"IntlBackslash": 0x3c,
		"NumpadAdd":     0xffab, "NumpadSubtract": 0xffad, "NumpadMultiply": 0xffaa, "NumpadDivide": 0xffaf,
		"NumpadDecimal": 0xffae, "NumpadEnter": 0xff8d, "NumLock": 0xff7f,
	}
	for c := 'A'; c <= 'Z'; c++ {
		m["Key"+string(c)] = uint32(c - 'A' + 'a')
	}
	for d := '0'; d <= '9'; d++ {
		m["Digit"+string(d)] = uint32(d)
		m["Numpad"+string(d)] = uint32(0xffb0 + d - '0')
	}
	for i := 1; i <= 12; i++ {
		m["F"+itoa(i)] = uint32(0xffbe + i - 1)
	}
	return m
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return string(rune('0'+i/10)) + string(rune('0'+i%10))
}
