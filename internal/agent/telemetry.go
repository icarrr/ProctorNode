package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

// AgentVersion is reported in Hello; set from main.
var AgentVersion = "dev"

// collectTelemetry samples CPU, memory, disk and uptime. CPU is measured
// since the previous call (non-blocking), so the first sample may read 0.
func collectTelemetry() protocol.Telemetry {
	var t protocol.Telemetry
	if p, err := cpu.Percent(0, false); err == nil && len(p) > 0 {
		t.CPUPercent = round1(p[0])
	}
	if m, err := mem.VirtualMemory(); err == nil {
		t.MemPercent = round1(m.UsedPercent)
	}
	if d, err := disk.Usage(platform.SystemDiskPath()); err == nil {
		t.DiskPercent = round1(d.UsedPercent)
		t.DiskFreeGB = round1(float64(d.Free) / (1 << 30))
	}
	if up, err := host.Uptime(); err == nil {
		t.UptimeSeconds = up
	}
	t.Time = time.Now().UnixMilli()
	return t
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

// systemInfo describes this machine for registration and Hello.
type systemInfo struct {
	MachineID string
	Hostname  string
	OS        string
	OSVersion string
	Arch      string
}

func readSystemInfo() systemInfo {
	si := systemInfo{OS: runtime.GOOS, Arch: runtime.GOARCH}
	si.Hostname, _ = os.Hostname()
	if h, err := host.Info(); err == nil {
		si.MachineID = h.HostID
		si.OSVersion = strings.TrimSpace(h.Platform + " " + h.PlatformVersion)
		if h.Hostname != "" {
			si.Hostname = h.Hostname
		}
	}
	if si.MachineID == "" {
		// Fallback: stable per hostname. Weaker, but keeps re-registration idempotent.
		sum := sha256.Sum256([]byte("proctornode:" + si.Hostname))
		si.MachineID = "host-" + hex.EncodeToString(sum[:8])
	}
	return si
}

func (si systemInfo) hello(caps protocol.Capabilities, binarySum string) protocol.Hello {
	return protocol.Hello{
		ProtocolVersion: protocol.Version,
		AgentVersion:    AgentVersion,
		AgentType:       "native",
		Hostname:        si.Hostname,
		OS:              si.OS,
		OSVersion:       si.OSVersion,
		Arch:            si.Arch,
		Capabilities:    caps,
		BinarySHA256:    binarySum,
	}
}
