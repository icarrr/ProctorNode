package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/helperipc"
	"github.com/icarrr/proctornode/internal/platform"
	"github.com/icarrr/proctornode/internal/protocol"
)

// defaultPowerDelay gives the result time to reach the console before the
// machine goes down.
const defaultPowerDelay = 3 * time.Second

func (a *Agent) capabilities() protocol.Capabilities {
	if a.Capabilities != nil {
		return a.Capabilities()
	}
	return platform.Capabilities()
}

func (a *Agent) awake() platform.KeepAwake {
	if a.Awake != nil {
		return a.Awake
	}
	return platform.SystemKeepAwake()
}

func (a *Agent) power() platform.Power {
	if a.Power != nil {
		return a.Power
	}
	return platform.SystemPower()
}

// handleCommand runs one console command and writes its Result. It runs in
// its own goroutine so slow commands never block heartbeats or other reads.
func (a *Agent) handleCommand(ctx context.Context, c *websocket.Conn, env protocol.Envelope) {
	var cmd protocol.Command
	var res protocol.Result
	if err := env.DecodePayload(&cmd); err != nil {
		res = protocol.ResultError(protocol.CodeBadRequest, err)
	} else {
		res = a.dispatch(ctx, cmd)
	}
	if !res.OK {
		a.Log.Warn("command failed", "action", cmd.Action, "code", res.Code, "err", res.Error)
	}
	if err := write(ctx, c, protocol.TypeResult, res, env.ID); err != nil {
		a.Log.Warn("send command result", "action", cmd.Action, "err", err)
	}
}

func (a *Agent) dispatch(ctx context.Context, cmd protocol.Command) protocol.Result {
	caps := a.capabilities()
	switch cmd.Action {
	case protocol.ActionRestart, protocol.ActionShutdown:
		if !caps.Power {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		restart := cmd.Action == protocol.ActionRestart
		delay := a.PowerDelay
		if delay == 0 {
			delay = defaultPowerDelay
		}
		a.Log.Warn("power action requested by console", "action", cmd.Action, "in", delay)
		time.AfterFunc(delay, func() {
			var err error
			if restart {
				err = a.power().Restart()
			} else {
				err = a.power().Shutdown()
			}
			if err != nil {
				a.Log.Error("power action failed", "action", cmd.Action, "err", err)
			}
		})
		return protocol.ResultOK(nil)

	case protocol.ActionProcesses:
		if !caps.Processes {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		procs, err := listProcesses(ctx, time.Second)
		if err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		return protocol.ResultOK(procs)

	case protocol.ActionKeepAwake:
		if !caps.KeepAwake {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var p protocol.KeepAwakeParams
		if json.Unmarshal(cmd.Params, &p) != nil {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid power.keep_awake params"))
		}
		if _, err := a.Store.Update(func(st *State) { st.KeepAwake = p.On }); err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		if err := a.awake().Set(p.On); err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		if a.sup != nil {
			a.sup.Send(helperipc.TKeepAwake, p) // screensaver/display in the session; resent on helper start
		}
		a.Log.Info("keep-awake set by console", "on", p.On)
		a.stateChanged()
		return protocol.ResultOK(nil)

	case protocol.ActionLockSet:
		if !caps.Lock {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var p protocol.LockParams
		if err := json.Unmarshal(cmd.Params, &p); err != nil {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid lock.set params"))
		}
		if a.sup == nil {
			return protocol.ResultError(protocol.CodeError, errors.New("desktop supervisor not running"))
		}
		applied, note, err := a.sup.SetLock(p.Locked, p.Message)
		if err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		a.Log.Info("lock state set by console", "locked", p.Locked, "applied", applied, "note", note)
		return protocol.ResultOK(protocol.LockResult{Applied: applied, Note: note})

	case protocol.ActionNotify:
		if !caps.Notify {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var p protocol.NotifyParams
		if json.Unmarshal(cmd.Params, &p) != nil || p.Text == "" {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid notify.show params"))
		}
		// Live only: with no helper (nobody logged in) the message is dropped and the console told why.
		if err := a.toHelper(helperipc.TNotify, p); err != nil {
			return protocol.ResultOK(protocol.LockResult{Applied: false, Note: err.Error()})
		}
		a.Log.Info("message shown", "text", p.Text)
		return protocol.ResultOK(protocol.LockResult{Applied: true})

	case protocol.ActionScreenStart, protocol.ActionScreenStop, protocol.ActionScreenKeyframe:
		if !caps.Screen {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		if a.sup == nil {
			return protocol.ResultError(protocol.CodeError, errors.New("desktop supervisor not running"))
		}
		switch cmd.Action {
		case protocol.ActionScreenStart:
			var p protocol.ScreenParams
			if json.Unmarshal(cmd.Params, &p) != nil {
				return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid screen.start params"))
			}
			// Desired state: accepted even with nobody logged in. The viewer
			// sees why, and the stream starts by itself with the helper.
			running, note, err := a.sup.SetScreen(&p)
			if err != nil {
				return protocol.ResultError(protocol.CodeError, err)
			}
			if !running && note != "" {
				a.emit(protocol.EventScreenInfo, protocol.ScreenInfo{Error: note})
			}
		case protocol.ActionScreenStop:
			if _, _, err := a.sup.SetScreen(nil); err != nil {
				return protocol.ResultError(protocol.CodeError, err)
			}
		default:
			a.sup.Send(helperipc.TKeyframe, nil) // no helper: nothing to repaint
		}
		return protocol.ResultOK(nil)

	case protocol.ActionRemoteBegin, protocol.ActionRemoteEnd:
		if !caps.Input || !caps.Screen {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var err error
		if cmd.Action == protocol.ActionRemoteBegin {
			var p protocol.RemoteParams
			if json.Unmarshal(cmd.Params, &p) != nil || p.Operator == "" {
				return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid remote.begin params"))
			}
			if !a.sup.Status().Caps.Input {
				return protocol.ResultError(protocol.CodeError, errors.New("remote input is not available in this session"))
			}
			a.Log.Warn("remote assistance session started", "operator", p.Operator)
			err = a.toHelper(helperipc.TRemoteBegin, p)
		} else {
			a.Log.Info("remote assistance session ended")
			err = a.toHelper(helperipc.TRemoteEnd, nil)
		}
		if err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		return protocol.ResultOK(nil)

	case protocol.ActionPolicySet:
		var p protocol.Policy
		if err := json.Unmarshal(cmd.Params, &p); err != nil {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid policy.set params"))
		}
		if err := a.setPolicy(p); err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		a.Log.Info("exam policy updated", "exam", p.ExamID, "active", p.Active, "mode", p.Mode, "apps", len(p.Apps))
		return protocol.ResultOK(nil)

	case protocol.ActionFileFetch:
		if !caps.FileTransfer {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var job protocol.FileFetch
		if err := json.Unmarshal(cmd.Params, &job); err != nil || job.TransferID == 0 {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid file.fetch params"))
		}
		if a.dl == nil {
			return protocol.ResultError(protocol.CodeError, errors.New("downloader not running"))
		}
		queued, err := a.dl.enqueue(job)
		if err != nil {
			return protocol.ResultError(protocol.CodeError, err)
		}
		return protocol.ResultOK(map[string]bool{"queued": queued})

	case protocol.ActionAgentUpdate:
		if !caps.SelfUpdate {
			return protocol.ResultError(protocol.CodeUnsupported, platform.ErrUnsupported)
		}
		var p protocol.AgentUpdateParams
		if err := json.Unmarshal(cmd.Params, &p); err != nil {
			return protocol.ResultError(protocol.CodeBadRequest, errors.New("invalid agent.update params"))
		}
		return a.startUpdate(p)
	}
	return protocol.ResultError(protocol.CodeUnsupported, fmt.Errorf("unknown action %q", cmd.Action))
}

// toHelper forwards a message to the session helper, explaining the usual
// reason it is missing.
func (a *Agent) toHelper(t string, v any) error {
	if a.sup == nil {
		return errors.New("desktop supervisor not running")
	}
	if err := a.sup.Send(t, v); err != nil {
		if note := a.sup.Status().Note; note != "" {
			return errors.New(note)
		}
		return err
	}
	return nil
}
