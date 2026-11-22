package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	r, err := OpenRotating(path, 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n" // 40 bytes
	for i := 0; i < 10; i++ {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	r.Close()

	for _, p := range []string{path, path + ".1", path + ".2"} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s missing: %v", p, err)
		}
		if fi.Size() > 100 {
			t.Errorf("%s is %d bytes, over the limit", p, fi.Size())
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Error("kept more files than configured")
	}
}

func TestReopenAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.log")
	r, _ := OpenRotating(path, 1<<20, 1)
	r.Write([]byte("first\n"))
	r.Close()
	r, _ = OpenRotating(path, 1<<20, 1)
	r.Write([]byte("second\n"))
	r.Close()
	b, _ := os.ReadFile(path)
	if string(b) != "first\nsecond\n" {
		t.Fatalf("got %q", b)
	}
}

func TestSetupWritesFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	log, closer, err := Setup(dir, "console", false)
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hello", "k", "v")
	log.Debug("hidden")
	closer.Close()
	b, _ := os.ReadFile(Path(dir, "console"))
	if !strings.Contains(string(b), "msg=hello k=v") || strings.Contains(string(b), "hidden") {
		t.Fatalf("log file: %q", b)
	}
}
