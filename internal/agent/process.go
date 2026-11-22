package agent

import (
	"context"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/icarrr/proctornode/internal/protocol"
)

// listProcesses samples CPU time twice, `window` apart, so CPU% reflects
// current load (like Task Manager) rather than the average since the process
// started. CPU% is relative to total machine capacity (all cores = 100%).
func listProcesses(ctx context.Context, window time.Duration) ([]protocol.ProcessInfo, error) {
	procs, err := process.ProcessesWithContext(ctx)
	if err != nil {
		return nil, err
	}

	before := make(map[int32]float64, len(procs))
	for _, p := range procs {
		if t, err := p.TimesWithContext(ctx); err == nil {
			before[p.Pid] = t.User + t.System
		}
	}
	start := time.Now()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(window):
	}
	elapsed := time.Since(start).Seconds() * float64(runtime.NumCPU())

	out := make([]protocol.ProcessInfo, 0, len(procs))
	for _, p := range procs {
		name, err := p.NameWithContext(ctx)
		if err != nil {
			continue // exited, or not visible
		}
		info := protocol.ProcessInfo{PID: p.Pid, Name: name}
		info.User, _ = p.UsernameWithContext(ctx)
		if m, err := p.MemoryInfoWithContext(ctx); err == nil {
			info.RSS = m.RSS
		}
		if t0, ok := before[p.Pid]; ok && elapsed > 0 {
			if t, err := p.TimesWithContext(ctx); err == nil {
				if d := t.User + t.System - t0; d > 0 {
					info.CPU = round1(d / elapsed * 100)
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}
