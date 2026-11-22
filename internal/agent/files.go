package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/protocol"
)

const (
	downloadAttempts = 5
	progressEvery    = time.Second
)

// errPermanent marks failures that retrying cannot fix.
type errPermanent struct{ error }

// downloader runs file transfers one at a time, in arrival order.
type downloader struct {
	a    *Agent
	jobs chan protocol.FileFetch

	mu      sync.Mutex
	pending map[int64]bool // queued or running
}

func newDownloader(a *Agent) *downloader {
	return &downloader{a: a, jobs: make(chan protocol.FileFetch, 256), pending: map[int64]bool{}}
}

// enqueue adds a job unless the same transfer is already queued or running
// (the console resends unfinished jobs on every reconnect).
func (d *downloader) enqueue(j protocol.FileFetch) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[j.TransferID] {
		return false, nil
	}
	select {
	case d.jobs <- j:
		d.pending[j.TransferID] = true
		return true, nil
	default:
		return false, errors.New("download queue is full")
	}
}

func (d *downloader) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-d.jobs:
			d.process(ctx, j)
			d.mu.Lock()
			delete(d.pending, j.TransferID)
			d.mu.Unlock()
		}
	}
}

func (d *downloader) process(ctx context.Context, j protocol.FileFetch) {
	log := d.a.Log.With("transfer", j.TransferID, "file", j.Name)
	var path string
	var err error
	wait := 2 * time.Second
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		path, err = d.download(ctx, j)
		if err == nil || ctx.Err() != nil {
			break
		}
		var perm errPermanent
		if errors.As(err, &perm) {
			break
		}
		log.Warn("download interrupted; retrying", "attempt", attempt, "err", err)
		sleep(ctx, wait)
		wait = min(wait*2, 30*time.Second)
	}
	switch {
	case ctx.Err() != nil:
		// Agent stopping: the console still has this as unfinished and
		// resends it on reconnect; the .part file lets it resume.
	case err != nil:
		log.Error("download failed", "err", err)
		d.a.emit(protocol.EventFileProgress, protocol.FileProgress{TransferID: j.TransferID, Status: protocol.TransferFailed, Error: err.Error()})
	default:
		log.Info("file received", "path", path)
		d.a.emit(protocol.EventFileProgress, protocol.FileProgress{TransferID: j.TransferID, Status: protocol.TransferDone, Bytes: j.Size, Path: path})
	}
}

// download fetches one job, resuming a partial file, and returns the final path.
func (d *downloader) download(ctx context.Context, j protocol.FileFetch) (string, error) {
	name, err := filetransfer.CleanName(j.Name)
	if err != nil {
		return "", errPermanent{err}
	}
	dir := j.DestDir
	if dir == "" {
		dir = d.a.FilesDir
	}
	if !filepath.IsAbs(dir) {
		return "", errPermanent{fmt.Errorf("destination %q is not an absolute path on this computer", dir)}
	}
	final := filepath.Join(dir, name)

	// Already have it (e.g. the "done" report was lost in a disconnect).
	if fi, err := os.Stat(final); err == nil && fi.Size() == j.Size {
		if sum, err := fileSHA256(final); err == nil && strings.EqualFold(sum, j.SHA256) {
			return final, nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", errPermanent{fmt.Errorf("create %s: %w", dir, err)}
	}

	part := filepath.Join(dir, "."+name+".part")
	var offset int64
	if fi, err := os.Stat(part); err == nil {
		offset = fi.Size()
		if offset >= j.Size {
			offset = 0 // stale or complete-but-unverified: start over
		}
	}

	st, err := d.a.Store.Load()
	if err != nil {
		return "", err
	}
	client := d.a.currentClient()
	if client == nil {
		return "", errors.New("not connected to the console yet")
	}
	url := strings.TrimRight(st.ServerURL, "/") + "/api/agent/transfers/" + strconv.FormatInt(j.TransferID, 10) + "/content"
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+st.DeviceID+":"+st.DeviceToken)
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	// Downloads may take longer than the client's default timeout.
	dl := *client
	dl.Timeout = 0
	resp, err := dl.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		flags |= os.O_APPEND
	case http.StatusOK:
		flags |= os.O_TRUNC
		offset = 0
	case http.StatusRequestedRangeNotSatisfiable:
		os.Remove(part)
		return "", errors.New("partial file no longer matches; restarting")
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return "", errPermanent{fmt.Errorf("console refused the download: %s", resp.Status)}
	default:
		return "", fmt.Errorf("console returned %s", resp.Status)
	}

	out, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return "", errPermanent{err}
	}
	pw := &progressWriter{w: out, done: offset, report: func(n int64) {
		d.a.emit(protocol.EventFileProgress, protocol.FileProgress{TransferID: j.TransferID, Status: protocol.TransferDownloading, Bytes: n})
	}}
	pw.report(offset)
	_, copyErr := io.Copy(pw, resp.Body)
	if cerr := out.Close(); copyErr == nil {
		copyErr = cerr
	}
	if copyErr != nil {
		return "", copyErr // keep .part for the next attempt
	}
	if pw.done != j.Size {
		return "", fmt.Errorf("received %d of %d bytes", pw.done, j.Size)
	}

	sum, err := fileSHA256(part)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(sum, j.SHA256) {
		os.Remove(part)
		return "", errPermanent{errors.New("checksum mismatch; file discarded")}
	}
	if err := os.Rename(part, final); err != nil {
		return "", errPermanent{fmt.Errorf("move into place: %w", err)}
	}
	os.Chmod(final, 0o644) // readable by students; no-op on Windows
	return final, nil
}

// progressWriter counts bytes and reports at most once per progressEvery.
type progressWriter struct {
	w      io.Writer
	done   int64
	last   time.Time
	report func(int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if time.Since(p.last) >= progressEvery {
		p.last = time.Now()
		p.report(p.done)
	}
	return n, err
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
