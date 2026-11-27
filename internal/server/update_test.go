package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/protocol"
)

func TestUpdateAgentAction(t *testing.T) {
	h := newHarness(t)
	h.login()
	ctx := context.Background()

	dir := t.TempDir()
	bin := []byte("new agent build")
	os.WriteFile(filepath.Join(dir, "proctornode-agent-linux-amd64"), bin, 0o755)
	h.srv.AgentsDir = dir
	s := sha256.Sum256(bin)
	newSum := hex.EncodeToString(s[:])

	caps := protocol.Capabilities{Monitoring: true, SelfUpdate: true}
	hello := func(name, arch, sum string, caps protocol.Capabilities) protocol.Hello {
		return protocol.Hello{Hostname: name, AgentType: "native", OS: "linux", Arch: arch, BinarySHA256: sum, Capabilities: caps}
	}
	old := h.connectAgentHello(t, "pc-old", hello("pc-old", "amd64", "aa", caps), true, okReply)
	current := h.connectAgentHello(t, "pc-current", hello("pc-current", "amd64", newSum, caps), true, okReply)
	tooOld := h.connectAgentHello(t, "pc-tooold", hello("pc-tooold", "amd64", "", protocol.Capabilities{Monitoring: true}), true, okReply)
	noBuild := h.connectAgentHello(t, "pc-arm", hello("pc-arm", "arm64", "bb", caps), true, okReply)
	inExam := h.connectAgentHello(t, "pc-exam", hello("pc-exam", "amd64", "cc", caps), true, okReply)

	// pc-exam sits in a room whose exam is running.
	room, _ := h.srv.Devices.CreateRoom(ctx, "Lab")
	h.srv.Devices.Update(ctx, inExam.id, "pc-exam", &room.ID, true)
	e, err := h.srv.Exams.Create(ctx, "Final", &room.ID, exam.Settings{}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	h.srv.Exams.Transition(ctx, e.ID, exam.Preparing, exam.Ready)
	if _, err := h.srv.Exams.Transition(ctx, e.ID, exam.Ready, exam.Running); err != nil {
		t.Fatal(err)
	}

	// The device list flags only the outdated agent with a build available.
	var list []device.Device
	h.do("GET", "/api/devices", nil, &list)
	flagged := map[string]bool{}
	for _, d := range list {
		flagged[d.ID] = d.UpdateAvailable
	}
	if !flagged[old.id] || flagged[current.id] || flagged[noBuild.id] || flagged[tooOld.id] {
		t.Errorf("update_available wrong: %v", flagged)
	}

	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{
		"action":     "update_agent",
		"device_ids": []string{old.id, current.id, tooOld.id, noBuild.id, inExam.id},
	}, &results)
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	want := map[string]string{
		old.id: StatusOK, current.id: StatusOK, tooOld.id: StatusUnsupported,
		noBuild.id: StatusError, inExam.id: StatusError,
	}
	for id, st := range want {
		if got[id].Status != st {
			t.Errorf("%s: %+v, want %s", id, got[id], st)
		}
	}
	if got[current.id].Error != "already up to date" {
		t.Errorf("current agent: %+v", got[current.id])
	}

	// Only the outdated agent got the command, naming the console's build.
	cmd := old.next(t, isAction(protocol.ActionAgentUpdate))
	var p protocol.AgentUpdateParams
	json.Unmarshal(cmd.Params, &p)
	if p.Path != "/install/agent/linux-amd64" || p.SHA256 != newSum {
		t.Errorf("params %+v", p)
	}
	for _, fa := range []*fakeAgent{current, tooOld, noBuild, inExam} {
		fa.none(t, protocol.ActionAgentUpdate)
	}

	// A failure reported later by the agent is audited.
	old.send(t, protocol.TypeEvent, protocol.NewEvent(protocol.EventUpdateFailed, protocol.AgentUpdateFailed{Error: "checksum mismatch"}))
	waitUntil(t, "failure audited", func() bool {
		l, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionAgentUpdateFail})
		return len(l) == 1 && l[0].Detail == "checksum mismatch"
	})
	if l, _ := h.srv.Audit.List(ctx, audit.Filter{Action: audit.ActionUpdateAgent}); len(l) != 5 {
		t.Errorf("UPDATE_AGENT audit entries = %d, want 5", len(l))
	}
}

func TestUpdateChromebookAction(t *testing.T) {
	h := newHarness(t)
	h.login()
	h.srv.ExtensionFS = fstest.MapFS{"manifest.json": {Data: []byte(`{"version":"0.4.0"}`)}}

	cb := func(name, version string, caps protocol.Capabilities) protocol.Hello {
		return protocol.Hello{Hostname: name, AgentType: "chromeos", OS: "chromeos", AgentVersion: version, Capabilities: caps}
	}
	withUpdate := protocol.Capabilities{Monitoring: true, SelfUpdate: true}
	old := h.connectAgentHello(t, "cb-old", cb("cb-old", "0.3.9", withUpdate), true, okReply)
	current := h.connectAgentHello(t, "cb-current", cb("cb-current", "0.4.0", withUpdate), true, okReply)
	legacy := h.connectAgentHello(t, "cb-legacy", cb("cb-legacy", "0.3.0", protocol.Capabilities{Monitoring: true}), true, okReply)

	var list []device.Device
	h.do("GET", "/api/devices", nil, &list)
	flagged := map[string]bool{}
	for _, d := range list {
		flagged[d.ID] = d.UpdateAvailable
	}
	if !flagged[old.id] || flagged[current.id] || !flagged[legacy.id] {
		t.Errorf("update_available wrong: %v", flagged)
	}

	var results []ActionResult
	h.do("POST", "/api/actions", map[string]any{"action": "update_agent", "device_ids": []string{old.id, current.id, legacy.id}}, &results)
	got := map[string]ActionResult{}
	for _, r := range results {
		got[r.DeviceID] = r
	}
	if got[old.id].Status != StatusOK || got[current.id].Error != "already up to date" || got[legacy.id].Status != StatusUnsupported {
		t.Errorf("results: %+v", results)
	}

	cmd := old.next(t, isAction(protocol.ActionAgentUpdate))
	var p protocol.AgentUpdateParams
	json.Unmarshal(cmd.Params, &p)
	if p.Version != "0.4.0" || p.Path != "" || p.SHA256 != "" {
		t.Errorf("params %+v", p)
	}
	current.none(t, protocol.ActionAgentUpdate)
	legacy.none(t, protocol.ActionAgentUpdate)
}

func TestVersionNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.10.0", "0.9.1", true}, {"0.4.0", "0.4", false}, {"1.0", "0.99.99", true}, {"0.3.0", "0.4.0", false}, {"0.4.0", "", true},
	} {
		if got := versionNewer(c.a, c.b); got != c.want {
			t.Errorf("versionNewer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
