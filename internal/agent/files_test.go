package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icarrr/proctornode/internal/protocol"
)

// contentServer serves body for any transfer and records Range headers.
type contentServer struct {
	*httptest.Server
	mu     sync.Mutex
	ranges []string
}

func newContentServer(t *testing.T, body string) *contentServer {
	cs := &contentServer{}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dev1:tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		cs.mu.Lock()
		cs.ranges = append(cs.ranges, r.Header.Get("Range"))
		cs.mu.Unlock()
		http.ServeContent(w, r, "f", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(cs.Close)
	return cs
}

func newTestAgent(t *testing.T, serverURL string) *Agent {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store.Save(State{ServerURL: serverURL, DeviceID: "dev1", DeviceToken: "tok"})
	a := &Agent{Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), FilesDir: t.TempDir()}
	a.setConn(nil, http.DefaultClient)
	return a
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestDownloadResumesFromPartialFile(t *testing.T) {
	body := strings.Repeat("0123456789", 1000)
	cs := newContentServer(t, body)
	a := newTestAgent(t, cs.URL)
	d := newDownloader(a)
	job := protocol.FileFetch{TransferID: 7, Name: "../../exam.pdf", Size: int64(len(body)), SHA256: sha(body)}

	// Pretend an earlier attempt got the first 4000 bytes.
	os.WriteFile(filepath.Join(a.FilesDir, ".exam.pdf.part"), []byte(body[:4000]), 0o644)

	path, err := d.download(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(a.FilesDir, "exam.pdf") {
		t.Fatalf("name not sanitised: %s", path)
	}
	got, _ := os.ReadFile(path)
	if string(got) != body {
		t.Fatal("content mismatch after resume")
	}
	if len(cs.ranges) != 1 || cs.ranges[0] != "bytes=4000-" {
		t.Fatalf("expected one resumed request, got %q", cs.ranges)
	}
	if _, err := os.Stat(filepath.Join(a.FilesDir, ".exam.pdf.part")); !os.IsNotExist(err) {
		t.Fatal(".part left behind")
	}

	// Second fetch of the same job: file already present, no request.
	if _, err := d.download(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(cs.ranges) != 1 {
		t.Fatalf("re-downloaded an existing file: %q", cs.ranges)
	}
}

func TestDownloadChecksumMismatch(t *testing.T) {
	cs := newContentServer(t, "tampered")
	a := newTestAgent(t, cs.URL)
	d := newDownloader(a)
	_, err := d.download(context.Background(), protocol.FileFetch{TransferID: 1, Name: "x.bin", Size: 8, SHA256: sha("original")})
	var perm errPermanent
	if !errors.As(err, &perm) || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("got %v", err)
	}
	entries, _ := os.ReadDir(a.FilesDir)
	if len(entries) != 0 {
		t.Fatalf("files left after mismatch: %v", entries)
	}
}

func TestDownloadRejectsBadDestinations(t *testing.T) {
	a := newTestAgent(t, "http://unused")
	d := newDownloader(a)
	for _, j := range []protocol.FileFetch{
		{TransferID: 1, Name: "..", Size: 1},
		{TransferID: 2, Name: "ok.txt", Size: 1, DestDir: "relative/dir"},
	} {
		var perm errPermanent
		if _, err := d.download(context.Background(), j); !errors.As(err, &perm) {
			t.Errorf("%+v: got %v", j, err)
		}
	}
}

func TestEnqueueDeduplicates(t *testing.T) {
	d := newDownloader(&Agent{})
	j := protocol.FileFetch{TransferID: 3}
	if ok, _ := d.enqueue(j); !ok {
		t.Fatal("first enqueue rejected")
	}
	if ok, _ := d.enqueue(j); ok {
		t.Fatal("duplicate enqueued")
	}
}

func TestAgentReceivesFileEndToEnd(t *testing.T) {
	c := newConsole(t)
	ctx := context.Background()
	token, _, _ := c.auth.CreateEnrollmentToken(ctx, "test", 0)
	filesDir := t.TempDir()
	store, _ := runAgent(t, State{ServerURL: c.ts.URL, EnrollmentToken: token}, func(a *Agent) {
		a.FilesDir = filesDir
	})
	var id string
	waitFor(t, "online", func() bool {
		st, _ := store.Load()
		id = st.DeviceID
		return id != "" && c.registry.IsOnline(id)
	})
	c.devices.Update(ctx, id, "PC-001", nil, true)
	hc := c.operator(t)

	body := strings.Repeat("exam ", 50000)
	req, _ := http.NewRequest("POST", c.ts.URL+"/api/files?name=exam.pdf", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := hc.Do(req)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("upload: %v %v", err, resp)
	}
	var f struct{ ID int64 }
	decodeJSON(t, resp, &f)

	resp, err = hc.Post(c.ts.URL+"/api/transfers", "application/json",
		strings.NewReader(`{"file_id":`+itoa(f.ID)+`,"device_ids":["`+id+`"]}`))
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("transfer: %v %v", err, resp)
	}
	resp.Body.Close()

	final := filepath.Join(filesDir, "exam.pdf")
	waitFor(t, "file on disk", func() bool {
		b, err := os.ReadFile(final)
		return err == nil && string(b) == body
	})
	waitFor(t, "target done", func() bool {
		list, _ := c.files.ListTransfers(ctx, id, 1)
		return len(list) == 1 && list[0].Targets[0].Status == protocol.TransferDone
	})
}
