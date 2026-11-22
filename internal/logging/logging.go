// Package logging sets up slog to write to stderr and to a size-rotated log
// file. A Windows service has no console, so the file is the only place its
// logs survive.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

const (
	DefaultMaxBytes = 10 << 20 // per file
	DefaultKeep     = 5        // rotated files kept: name.log.1 … name.log.5
)

// RotatingFile is an io.Writer that starts a new file when the current one
// would exceed MaxBytes, keeping Keep older files.
type RotatingFile struct {
	path     string
	maxBytes int64
	keep     int

	mu   sync.Mutex
	f    *os.File
	size int64
}

// OpenRotating opens (appending to) path.
func OpenRotating(path string, maxBytes int64, keep int) (*RotatingFile, error) {
	r := &RotatingFile{path: path, maxBytes: maxBytes, keep: keep}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, fi.Size()
	return nil
}

func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.maxBytes {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotate shifts name.log.N-1 → name.log.N … name.log → name.log.1. Caller holds mu.
func (r *RotatingFile) rotate() error {
	r.f.Close()
	r.f = nil
	os.Remove(fmt.Sprintf("%s.%d", r.path, r.keep))
	for i := r.keep - 1; i >= 1; i-- {
		os.Rename(fmt.Sprintf("%s.%d", r.path, i), fmt.Sprintf("%s.%d", r.path, i+1))
	}
	if r.keep > 0 {
		os.Rename(r.path, r.path+".1")
	} else {
		os.Remove(r.path)
	}
	return r.open()
}

func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// Setup returns a logger writing to stderr and <dir>/<name>.log. If the file
// cannot be opened (e.g. no permission), it logs to stderr only and returns
// the error so the caller can warn; the returned logger is always usable.
func Setup(dir, name string, debug bool) (*slog.Logger, io.Closer, error) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, opts)), io.NopCloser(nil), err
	}
	f, err := OpenRotating(filepath.Join(dir, name+".log"), DefaultMaxBytes, DefaultKeep)
	if err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, opts)), io.NopCloser(nil), err
	}
	// stderr first: io.MultiWriter stops at the first failing writer.
	return slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, f), opts)), f, nil
}

// Path returns the log file path Setup uses.
func Path(dir, name string) string { return filepath.Join(dir, name+".log") }
