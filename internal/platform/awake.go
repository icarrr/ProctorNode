package platform

// KeepAwake holds off system sleep and screen dimming while an operator
// wants the machine awake (an exam room). It uses the OS keep-awake API,
// never cursor movement, so it doesn't interfere with the student.
// A closed laptop lid still sleeps; that needs a power plan or Admin policy.
type KeepAwake interface {
	Set(on bool) error
	Held() bool // the request is currently in force (telemetry)
}

// SystemKeepAwake is the service-level implementation for this OS.
func SystemKeepAwake() KeepAwake { return systemAwake }

// ScreenAwake is implemented by desktops that can also stop the session's
// screensaver and display power-off (run by the session helper).
type ScreenAwake interface {
	SetAwake(on bool) error
}
