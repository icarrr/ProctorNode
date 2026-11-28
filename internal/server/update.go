package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/device"
	"github.com/icarrr/proctornode/internal/exam"
	"github.com/icarrr/proctornode/internal/protocol"
)

// Agent self-update.
//
// Native agents: the console serves its agent builds at
// /install/agent/<os>-<arch> (the same files the setup one-liner installs).
// "Update agent" tells each one to fetch the build for its platform; the agent
// verifies the SHA-256, swaps its binary and restarts.
//
// Chromebooks (unpacked extension): an extension can't rewrite its own files,
// so "Update agent" only opens the console's update page on the Chromebook.
// Someone copies the new files over the extension's folder, and the extension
// notices the newer manifest on disk and reloads itself.

// browserAgent reports whether a device runs the browser extension agent:
// "browser" since 0.6.0 (ChromeOS and desktop Chrome/Edge), "chromeos" before.
func browserAgent(d device.Device) bool { return d.AgentType == "browser" || d.AgentType == "chromeos" }

// agentPlatform is the build a native device runs, or "" for ChromeOS and unknown platforms.
func agentPlatform(d device.Device) string {
	if d.AgentType != "native" {
		return ""
	}
	flavor := d.OS
	if flavor == "windows" && legacyWindows(d.OSVersion) {
		flavor = "windows7" // the regular build doesn't start on Windows 7/8.1
	}
	p := flavor + "-" + d.Arch
	if !slices.Contains(AgentPlatforms, p) {
		return ""
	}
	return p
}

// extensionVersion is the version of the extension built into this console
// ("" when there is none).
func (s *Server) extensionVersion() string {
	s.extVersion.once.Do(func() {
		if s.ExtensionFS == nil {
			return
		}
		b, err := fs.ReadFile(s.ExtensionFS, "manifest.json")
		if err != nil {
			return
		}
		var m struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(b, &m) == nil {
			s.extVersion.v = m.Version
		}
	})
	return s.extVersion.v
}

// versionNewer reports whether dotted version a is newer than b ("0.10.0" > "0.9.1").
// Missing or non-numeric parts count as 0.
func versionNewer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// updateAvailable: the console holds a newer or different agent than the
// device runs. Native agents are compared by binary hash, the extension by version.
func (s *Server) updateAvailable(d device.Device) bool {
	if browserAgent(d) {
		v := s.extensionVersion()
		return v != "" && d.AgentVersion != "" && versionNewer(v, d.AgentVersion)
	}
	p := agentPlatform(d)
	if p == "" || d.AgentSHA256 == "" {
		return false
	}
	sum, err := s.agentHash(p)
	return err == nil && sum != d.AgentSHA256
}

// updateAgent sends agent.update to one device.
func (s *Server) updateAgent(ctx context.Context, d device.Device) ActionResult {
	out := ActionResult{DeviceID: d.ID, Name: d.Name}
	chromeos := browserAgent(d)
	if st := s.checkDevice(d, func(c protocol.Capabilities) bool { return c.SelfUpdate }); st != "" {
		out.Status = st
		if st == StatusUnsupported {
			out.Error = "agent too old to update itself (re-run the setup line once) or not running as a service"
			if chromeos {
				out.Error = "extension too old to be updated from the console: copy the new version onto it by hand once"
			}
		}
		return out
	}
	var params protocol.AgentUpdateParams
	if chromeos {
		v := s.extensionVersion()
		if v == "" {
			out.Status, out.Error = StatusError, "this console has no Chromebook agent built in"
			return out
		}
		if !versionNewer(v, d.AgentVersion) {
			out.Status, out.Error = StatusOK, "already up to date"
			return out
		}
		params.Version = v
	} else {
		p := agentPlatform(d)
		sum, err := s.agentHash(p)
		if p == "" || err != nil {
			want := p
			if want == "" {
				want = d.OS + "-" + d.Arch
			}
			out.Status, out.Error = StatusError, "the console has no agent build for "+want
			return out
		}
		if sum == d.AgentSHA256 {
			out.Status, out.Error = StatusOK, "already up to date"
			return out
		}
		params.Path, params.SHA256 = "/install/agent/"+p, sum
	}
	// A restart takes the agent offline for a few seconds and restarts the
	// desktop helper; on a Chromebook it opens a page. Never while students
	// are sitting the exam.
	if d.RoomID != nil && s.Exams != nil {
		e, ok, err := s.Exams.ActiveInRoom(ctx, *d.RoomID)
		if err != nil {
			out.Status, out.Error = StatusError, err.Error()
			return out
		}
		if ok && (e.Status == exam.Running || e.Status == exam.Finishing) {
			out.Status, out.Error = StatusError, "exam in progress in this room: update after it completes"
			return out
		}
	}
	res, err := s.agents.request(ctx, d.ID, protocol.ActionAgentUpdate, params, commandTimeout)
	out = withResult(out, res, err)
	if out.Status == StatusOK {
		var r struct {
			UpToDate bool `json:"up_to_date"`
		}
		switch {
		case json.Unmarshal(res.Data, &r) == nil && r.UpToDate:
			out.Error = "already up to date"
		case chromeos:
			out.Error = "update page opened in the browser: click Update now there"
		default:
			out.Error = "updating; the agent restarts in a few seconds"
		}
	}
	return out
}

// onUpdateFailed audits an update the agent accepted but could not finish.
func (s *Server) onUpdateFailed(deviceID string, data json.RawMessage, log *slog.Logger) {
	var f protocol.AgentUpdateFailed
	json.Unmarshal(data, &f)
	name := deviceID
	if d, err := s.Devices.Get(contextBG(), deviceID); err == nil {
		name = d.Name
	}
	log.Warn("agent update failed", "err", f.Error)
	s.Audit.Record(contextBG(), audit.ActorSystem, audit.ActionAgentUpdateFail, name, f.Error, audit.ResultFailure)
}
