package main

import (
	"bufio"
	"flag"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/icarrr/proctornode/internal/logging"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/remote"
)

// selftest checks the desktop features on a real machine, without a
// console: run it as the student user in a normal desktop session.
//
//	proctornode-agent selftest [--input] [--lock-seconds 5] [--out DIR]
type checkResult struct {
	name, status, detail string
}

type selftest struct {
	results []checkResult
}

func (s *selftest) add(name, status, format string, args ...any) {
	s.results = append(s.results, checkResult{name, status, fmt.Sprintf(format, args...)})
	fmt.Printf("  %-4s  %-16s %s\n", status, name, fmt.Sprintf(format, args...))
}

func runSelftest(args []string) error {
	fs := flag.NewFlagSet("selftest", flag.ExitOnError)
	withInput := fs.Bool("input", false, "also move the mouse in a small square to test remote input")
	lockSecs := fs.Int("lock-seconds", 5, "how long to show the lock overlay")
	outDir := fs.String("out", ".", "where to save selftest-screen.png")
	dataDir := fs.String("data-dir", platform.DefaultAgentDataDir(), "agent data directory (for the service log check)")
	fs.Parse(args)

	fmt.Printf("ProctorNode agent self-test %s (%s/%s)\n\n", version, runtime.GOOS, runtime.GOARCH)
	s := &selftest{}

	// 1. Session discovery, as the service sees it.
	if sess, ok, err := platform.ActiveSession(); err != nil {
		s.add("session", "FAIL", "lookup failed: %v", err)
	} else if !ok {
		s.add("session", "SKIP", "no interactive session found (macOS, or nobody logged in at the console)")
	} else if !sess.HasDesktop() {
		s.add("session", "FAIL", "user %q, kind %q: no usable desktop (Wayland? log in with an Xorg session)", sess.User, sess.Kind)
	} else {
		s.add("session", "PASS", "user %q, kind %s %s", sess.User, sess.Kind, sess.Display)
	}

	// 2. Desktop.
	d, err := platform.NewDesktop()
	if err != nil {
		s.add("desktop", "FAIL", "%v", err)
		return s.finish()
	}
	defer d.Close()
	caps := d.Caps()
	s.add("desktop", map[bool]string{true: "PASS", false: "SKIP"}[caps.Lock || caps.Screen],
		"lock=%v screen=%v input=%v", caps.Lock, caps.Screen, caps.Input)

	// 3. Capture and encoder.
	if caps.Screen {
		s.checkCapture(d, *outDir)
	} else {
		s.add("capture", "SKIP", "not supported on this platform")
	}

	// 4. Lock overlay (visual check).
	if caps.Lock {
		fmt.Printf("\n  → The screen will lock for %d s. Check: every monitor covered, Win / Alt+Tab do nothing.\n\n", *lockSecs)
		time.Sleep(time.Second)
		if err := d.Lock(fmt.Sprintf("ProctorNode self-test — unlocks in %d seconds", *lockSecs)); err != nil {
			s.add("lock", "FAIL", "%v", err)
		} else {
			time.Sleep(time.Duration(*lockSecs) * time.Second)
			if err := d.Unlock(); err != nil {
				s.add("lock", "FAIL", "unlock: %v", err)
			} else {
				s.add("lock", "PASS", "overlay shown and removed (confirm visually that it covered everything)")
			}
		}
		if err := d.Banner("Remote assistance active · Operator: self-test"); err != nil {
			s.add("banner", "FAIL", "%v", err)
		} else {
			time.Sleep(3 * time.Second)
			d.Banner("")
			s.add("banner", "PASS", "red strip shown at the top for 3 s (confirm visually)")
		}
	} else {
		s.add("lock", "SKIP", "not supported on this platform")
	}

	// 5. Input.
	switch {
	case !*withInput:
		s.add("input", "SKIP", "run with --input to move the mouse in a small square")
	case !caps.Input:
		s.add("input", "SKIP", "not supported on this platform")
	default:
		s.checkInput(d)
	}

	// 6. Power: reported only, never executed.
	s.add("power", map[bool]string{true: "PASS", false: "SKIP"}[platform.Capabilities().Power],
		"restart/shutdown available=%v (not executed)", platform.Capabilities().Power)

	// 7. Installed service: did it start the helper?
	s.checkServiceLog(*dataDir)
	return s.finish()
}

func (s *selftest) checkCapture(d platform.Desktop, outDir string) {
	var first *image.RGBA
	start := time.Now()
	const frames = 10
	for i := 0; i < frames; i++ {
		img, err := d.Capture()
		if err != nil {
			s.add("capture", "FAIL", "%v", err)
			return
		}
		if first == nil {
			first = img
		}
	}
	perFrame := time.Since(start) / frames
	b := first.Bounds()
	lit := 0
	samples := 0
	for y := b.Min.Y; y < b.Max.Y; y += 7 {
		for x := b.Min.X; x < b.Max.X; x += 7 {
			c := first.RGBAAt(x, y)
			if int(c.R)+int(c.G)+int(c.B) > 30 {
				lit++
			}
			samples++
		}
	}
	if samples == 0 || lit*100/samples < 1 {
		s.add("capture", "FAIL", "%dx%d but the image is black (secure desktop, or capture blocked)", b.Dx(), b.Dy())
	} else {
		s.add("capture", "PASS", "%dx%d, %.0f ms per frame (max %.0f fps)", b.Dx(), b.Dy(),
			float64(perFrame.Microseconds())/1000, 1/perFrame.Seconds())
	}

	scaled := remote.Scale(first, remote.Focus.Width, nil)
	path := filepath.Join(outDir, "selftest-screen.png")
	if f, err := os.Create(path); err == nil {
		png.Encode(f, scaled)
		f.Close()
		s.add("screenshot", "PASS", "saved %s — check it shows your desktop", path)
	} else {
		s.add("screenshot", "FAIL", "%v", err)
	}

	enc := &remote.Encoder{Quality: remote.Focus.Quality}
	t0 := time.Now()
	tiles, err := enc.Encode(scaled, true)
	if err != nil {
		s.add("encoder", "FAIL", "%v", err)
		return
	}
	size := 0
	for _, t := range tiles {
		size += len(t)
	}
	keyMs := time.Since(t0).Milliseconds()
	again, _ := enc.Encode(scaled, false)
	s.add("encoder", "PASS", "focus keyframe %d tiles, %d KB in %d ms; unchanged frame → %d tiles",
		len(tiles), size/1024, keyMs, len(again))
}

func (s *selftest) checkInput(d platform.Desktop) {
	reader, canRead := d.(platform.CursorReader)
	square := [][2]float64{{0.45, 0.45}, {0.55, 0.45}, {0.55, 0.55}, {0.45, 0.55}, {0.5, 0.5}}
	worst := 0.0
	for _, p := range square {
		if err := d.Inject(protocol.InputEvent{Kind: protocol.InputMove, X: p[0], Y: p[1]}); err != nil {
			s.add("input", "FAIL", "%v", err)
			return
		}
		time.Sleep(300 * time.Millisecond)
		if canRead {
			x, y, err := reader.CursorPos()
			if err == nil {
				worst = math.Max(worst, math.Max(math.Abs(x-p[0]), math.Abs(y-p[1])))
			}
		}
	}
	switch {
	case !canRead:
		s.add("input", "PASS", "mouse moved (confirm visually)")
	case worst <= 0.02:
		s.add("input", "PASS", "pointer landed within %.1f%% of every target", worst*100)
	default:
		s.add("input", "FAIL", "pointer off target by up to %.0f%% (DPI scaling or multi-monitor offset?)", worst*100)
	}
}

// checkServiceLog looks for the installed service's helper start in its log.
func (s *selftest) checkServiceLog(dataDir string) {
	path := logging.Path(filepath.Join(dataDir, "logs"), "agent")
	f, err := os.Open(path)
	if err != nil {
		s.add("service", "SKIP", "no agent log at %s (not installed, or run as Administrator/root to read it)", path)
		return
	}
	defer f.Close()
	var last string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.Contains(line, "session helper started") || strings.Contains(line, "cannot start session helper") ||
			strings.Contains(line, "session helper exited") || strings.Contains(line, "connected to console") {
			last = line
		}
	}
	switch {
	case last == "":
		s.add("service", "SKIP", "log has no helper or connection events yet: %s", path)
	case strings.Contains(last, "cannot start"):
		s.add("service", "FAIL", "%s", last)
	default:
		s.add("service", "PASS", "%s", last)
	}
}

func (s *selftest) finish() error {
	failed := 0
	for _, r := range s.results {
		if r.status == "FAIL" {
			failed++
		}
	}
	fmt.Println()
	if failed > 0 {
		return fmt.Errorf("%d check(s) failed — send this output and selftest-screen.png to your administrator", failed)
	}
	fmt.Println("All checks passed or were skipped.")
	return nil
}
