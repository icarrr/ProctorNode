package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/filetransfer"
	"github.com/icarrr/proctornode/internal/protocol"
)

func (h *harness) upload(t *testing.T, name, body string) filetransfer.File {
	t.Helper()
	req, _ := http.NewRequest("POST", h.ts.URL+"/api/files?name="+name, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := h.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	var f filetransfer.File
	decode(t, resp.Body, &f)
	return f
}

func agentGet(t *testing.T, url, auth, rng string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestFileTransferFlow(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()
	caps := protocol.Capabilities{FileTransfer: true}

	f := h.upload(t, "exam.pdf", "the exam questions")
	if f.Size != 18 || len(f.SHA256) != 64 {
		t.Fatalf("uploaded: %+v", f)
	}

	online := h.connectAgent(t, "pc-online", caps, true, okReply)
	offID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-off", Hostname: "pc-off"})
	h.srv.Devices.Update(ctx, offID, "pc-off", nil, true)
	pendID, _, _ := h.srv.Devices.Register(ctx, device.Registration{MachineID: "pc-pending", Hostname: "pc-pending"})

	var resp transferResponse
	code := h.do("POST", "/api/transfers", map[string]any{
		"file_id": f.ID, "device_ids": []string{online.id, offID, pendID},
	}, &resp)
	if code != http.StatusCreated {
		t.Fatalf("create transfer: %d", code)
	}
	if len(resp.Transfer.Targets) != 2 || len(resp.Skipped) != 1 || resp.Skipped[0].Status != StatusNotApproved {
		t.Fatalf("transfer: %+v", resp)
	}
	tid := resp.Transfer.ID

	// Online agent gets the fetch command at once and the target moves to "sent".
	cmd := online.next(t, isAction(protocol.ActionFileFetch))
	if !strings.Contains(string(cmd.Params), f.SHA256) {
		t.Fatalf("command: %+v", cmd)
	}
	targetStatus := func(dev string) string {
		tr, _ := h.srv.Files.GetTransfer(ctx, tid)
		for _, tg := range tr.Targets {
			if tg.DeviceID == dev {
				return tg.Status
			}
		}
		return ""
	}
	waitUntil(t, "sent", func() bool { return targetStatus(online.id) == protocol.TransferSent })
	if st := targetStatus(offID); st != protocol.TransferQueued {
		t.Fatalf("offline target: %s", st)
	}

	// Content endpoint: auth, target check, Range.
	url := h.ts.URL + "/api/agent/transfers/" + itoa(tid) + "/content"
	if r, _ := agentGet(t, url, "", ""); r.StatusCode != http.StatusUnauthorized {
		t.Errorf("no auth: %d", r.StatusCode)
	}
	other := h.connectAgent(t, "pc-other", caps, true, okReply)
	if r, _ := agentGet(t, url, other.id+":"+other.token, ""); r.StatusCode != http.StatusForbidden {
		t.Errorf("non-target: %d", r.StatusCode)
	}
	r, body := agentGet(t, url, online.id+":"+online.token, "")
	if r.StatusCode != 200 || body != "the exam questions" || r.Header.Get("X-Content-SHA256") != f.SHA256 {
		t.Errorf("full get: %d %q", r.StatusCode, body)
	}
	r, body = agentGet(t, url, online.id+":"+online.token, "bytes=4-")
	if r.StatusCode != http.StatusPartialContent || body != "exam questions" {
		t.Errorf("range get: %d %q", r.StatusCode, body)
	}

	// Progress events update the target.
	online.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventFileProgress,
		protocol.FileProgress{TransferID: tid, Status: protocol.TransferDone, Bytes: f.Size}))
	waitUntil(t, "done", func() bool { return targetStatus(online.id) == protocol.TransferDone })

	// The offline device receives the job as soon as it connects.
	off := h.connectAgent(t, "pc-off", caps, true, okReply)
	if off.id != offID {
		t.Fatal("re-registration changed the id")
	}
	off.next(t, isAction(protocol.ActionFileFetch))

	entries, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionSendFile})
	if len(entries) != 1 || entries[0].Target != "exam.pdf" || !strings.Contains(entries[0].Detail, "2 devices") {
		t.Fatalf("audit: %+v", entries)
	}
}

func TestTransferValidation(t *testing.T) {
	h := newHarness(t)
	h.login()
	f := h.upload(t, "a.txt", "x")
	dev := h.connectAgent(t, "pc-1", protocol.Capabilities{}, true, okReply) // no file_transfer

	var body map[string]any
	if code := h.do("POST", "/api/transfers", map[string]any{"file_id": f.ID, "device_ids": []string{dev.id}}, &body); code != http.StatusUnprocessableEntity {
		t.Errorf("unsupported only: %d %v", code, body)
	}
	if code := h.do("POST", "/api/transfers", map[string]any{"file_id": f.ID, "device_ids": []string{dev.id}, "dest_dir": "relative"}, nil); code != http.StatusBadRequest {
		t.Errorf("relative dest: %d", code)
	}
	if code := h.do("POST", "/api/transfers", map[string]any{"file_id": 999, "device_ids": []string{dev.id}}, nil); code != http.StatusNotFound {
		t.Errorf("missing file: %d", code)
	}

	req, _ := http.NewRequest("POST", h.ts.URL+"/api/files?name=..", bytes.NewReader([]byte("x")))
	req.Header.Set("Content-Type", "application/octet-stream")
	if resp, _ := h.c.Do(req); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad name: %d", resp.StatusCode)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func decode(t *testing.T, r io.Reader, v any) {
	t.Helper()
	if err := json.NewDecoder(r).Decode(v); err != nil {
		t.Fatal(err)
	}
}
