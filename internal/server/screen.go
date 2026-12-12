package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/icarrr/proctornode/internal/audit"
	"github.com/icarrr/proctornode/internal/protocol"
	"github.com/icarrr/proctornode/internal/remote"
)

const (
	maxScreenStreams = 25 // Screen Wall maximum page (PRD §11)
	remoteIdleLimit  = 10 * time.Minute
	keyframeEvery    = time.Second // rate limit for viewer-triggered keyframes
	// viewerQueue holds one full-frame round of a whole Screen Wall page
	// (25 × 640×480 thumbs = 2000 tiles): a page's agents start, and then
	// refresh every 10 s, at the same moment. At 512 each round overflowed,
	// and the lag keyframe it triggered sent another burst.
	viewerQueue = 2048
)

// screenState tracks who watches which device and active remote sessions.
type screenState struct {
	mu       sync.Mutex
	subs     map[string]map[*screenViewer]bool // device → viewers
	profile  map[string]remote.Profile         // device → profile requested from the agent
	info     map[string]protocol.ScreenInfo
	sessions map[string]*remoteSession // device → session
	lastKey  map[string]time.Time
	cmdLocks sync.Map // device → *sync.Mutex: serializes screen.start/stop (see syncCapture)
}

func newScreenState() *screenState {
	return &screenState{
		subs: map[string]map[*screenViewer]bool{}, profile: map[string]remote.Profile{},
		info: map[string]protocol.ScreenInfo{}, sessions: map[string]*remoteSession{}, lastKey: map[string]time.Time{},
	}
}

type screenViewer struct {
	user    string
	profile remote.Profile
	streams map[string]uint16 // device → stream id
	names   map[string]string
	send    chan viewerMsg
	gone    chan struct{}
	once    sync.Once
}

type viewerMsg struct {
	binary bool
	data   []byte
}

type remoteSession struct {
	viewer    *screenViewer
	operator  string
	name      string
	started   time.Time
	lastInput time.Time
}

func (v *screenViewer) close() { v.once.Do(func() { close(v.gone) }) }

// push queues a message; it reports false when the viewer is too slow.
func (v *screenViewer) push(m viewerMsg) bool {
	select {
	case v.send <- m:
		return true
	case <-v.gone:
		return true
	default:
		return false
	}
}

func (v *screenViewer) json(typ string, payload map[string]any) {
	payload["type"] = typ
	b, _ := json.Marshal(payload)
	v.push(viewerMsg{data: b})
}

// handleScreenWS streams device screens to the browser:
// GET /api/screen/ws?devices=a,b,c&profile=thumb|focus
func (s *Server) handleScreenWS(w http.ResponseWriter, r *http.Request) {
	ids := strings.Split(r.URL.Query().Get("devices"), ",")
	if len(ids) == 0 || ids[0] == "" || len(ids) > maxScreenStreams {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("give 1–%d device ids", maxScreenStreams))
		return
	}
	profile := remote.Thumb
	if r.URL.Query().Get("profile") == "focus" {
		profile = remote.Focus
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 10)

	v := &screenViewer{
		user: userFrom(r.Context()).Username, profile: profile,
		streams: map[string]uint16{}, names: map[string]string{},
		send: make(chan viewerMsg, viewerQueue), gone: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go s.viewerWriter(ctx, conn, v)

	var streams []map[string]any
	var ok []string
	for i, id := range ids {
		entry := map[string]any{"id": i + 1, "device_id": id}
		d, err := s.Devices.Get(ctx, id)
		switch {
		case err != nil:
			entry["error"] = "device not found"
		case !d.Approved:
			entry["error"] = "device not approved"
		case !d.Capabilities.Screen && d.LastSeen != nil:
			entry["error"] = "screen capture not supported on this device"
		default:
			v.streams[id] = uint16(i + 1)
			v.names[id] = d.Name
			ok = append(ok, id)
		}
		if err == nil {
			entry["name"] = d.Name
		}
		streams = append(streams, entry)
	}
	v.json("screen.streams", map[string]any{"streams": streams})
	for _, id := range ok {
		s.subscribe(v, id)
	}
	defer func() {
		v.close()
		for _, id := range ok {
			s.unsubscribe(v, id)
		}
	}()

	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return
		}
		s.viewerMessage(ctx, v, msg)
	}
}

func (s *Server) viewerWriter(ctx context.Context, conn *websocket.Conn, v *screenViewer) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-v.gone:
			return
		case m := <-v.send:
			typ := websocket.MessageText
			if m.binary {
				typ = websocket.MessageBinary
			}
			wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Write(wctx, typ, m.data)
			cancel()
			if err != nil {
				v.close()
				conn.CloseNow()
				return
			}
		}
	}
}

// subscribe adds a viewer to a device and makes sure the agent captures at
// a profile good enough for every viewer.
func (s *Server) subscribe(v *screenViewer, id string) {
	st := s.screens
	st.mu.Lock()
	if st.subs[id] == nil {
		st.subs[id] = map[*screenViewer]bool{}
	}
	st.subs[id][v] = true
	want := bestProfile(st.subs[id])
	cur, running := st.profile[id]
	st.profile[id] = want
	info, haveInfo := st.info[id]
	st.mu.Unlock()

	if haveInfo {
		v.json("screen.info", infoPayload(v.streams[id], info))
	}
	if !s.Registry.IsOnline(id) {
		v.json("screen.error", map[string]any{"stream": v.streams[id], "error": "device offline"})
		return
	}
	if !running || cur != want {
		go s.syncCapture(id)
	} else {
		go s.requestKeyframe(id, true)
	}
}

func (s *Server) unsubscribe(v *screenViewer, id string) {
	st := s.screens
	st.mu.Lock()
	delete(st.subs[id], v)
	remaining := len(st.subs[id])
	changed := false
	if remaining == 0 {
		delete(st.subs, id)
		delete(st.profile, id)
		changed = true
	} else if want := bestProfile(st.subs[id]); want != st.profile[id] {
		st.profile[id] = want
		changed = true
	}
	sess := st.sessions[id]
	st.mu.Unlock()

	if sess != nil && sess.viewer == v {
		s.endRemote(id, "viewer closed")
	}
	if changed {
		go s.syncCapture(id)
	}
}

func bestProfile(viewers map[*screenViewer]bool) remote.Profile {
	best := remote.Thumb
	for v := range viewers {
		if v.profile.Better(best) {
			best = v.profile
		}
	}
	return best
}

// syncCapture tells the agent what the viewers want right now: screen.start
// at the best requested profile, or screen.stop when nobody watches. Calls
// for one device run one at a time and each reads the state when it runs,
// so the last command the agent gets always matches the viewers left. Before,
// a stop and a start fired from separate goroutines (a wall switching pages
// closes one socket and opens another) could arrive in the wrong order and
// leave the tile frozen.
func (s *Server) syncCapture(id string) {
	l, _ := s.screens.cmdLocks.LoadOrStore(id, &sync.Mutex{})
	mu := l.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	s.screens.mu.Lock()
	p, watched := s.screens.profile[id]
	s.screens.mu.Unlock()
	if !watched {
		s.agents.request(contextBG(), id, protocol.ActionScreenStop, nil, commandTimeout)
		return
	}
	res, err := s.agents.request(contextBG(), id, protocol.ActionScreenStart,
		protocol.ScreenParams{Width: p.Width, FPS: p.FPS, Quality: p.Quality}, commandTimeout)
	if out := withResult(ActionResult{}, res, err); out.Status != StatusOK {
		msg := out.Error
		if msg == "" {
			msg = out.Status
		}
		s.toViewers(id, func(v *screenViewer) {
			v.json("screen.error", map[string]any{"stream": v.streams[id], "error": msg})
		})
	}
}

// requestKeyframe asks the agent to resend the whole screen (new or
// lagging viewer), at most once per keyframeEvery unless force.
func (s *Server) requestKeyframe(id string, force bool) {
	st := s.screens
	st.mu.Lock()
	if !force && time.Since(st.lastKey[id]) < keyframeEvery {
		st.mu.Unlock()
		return
	}
	st.lastKey[id] = time.Now()
	st.mu.Unlock()
	s.agents.request(contextBG(), id, protocol.ActionScreenKeyframe, nil, commandTimeout)
}

func (s *Server) toViewers(id string, fn func(*screenViewer)) {
	st := s.screens
	st.mu.Lock()
	viewers := make([]*screenViewer, 0, len(st.subs[id]))
	for v := range st.subs[id] {
		viewers = append(viewers, v)
	}
	st.mu.Unlock()
	for _, v := range viewers {
		fn(v)
	}
}

// onScreenFrame relays one tile from an agent to its viewers, stamping each
// copy with that viewer's stream id.
func (s *Server) onScreenFrame(id string, frame []byte) {
	if len(frame) < protocol.FrameHeaderSize {
		return
	}
	lagging := false
	s.toViewers(id, func(v *screenViewer) {
		b := append([]byte(nil), frame...)
		binary.BigEndian.PutUint16(b[2:], v.streams[id])
		if !v.push(viewerMsg{binary: true, data: b}) {
			lagging = true
		}
	})
	if lagging {
		go s.requestKeyframe(id, false) // dropped tiles leave holes; repaint everything
	}
}

func infoPayload(stream uint16, info protocol.ScreenInfo) map[string]any {
	return map[string]any{"stream": stream, "width": info.Width, "height": info.Height, "error": info.Error}
}

func (s *Server) onScreenInfo(id string, info protocol.ScreenInfo) {
	s.screens.mu.Lock()
	s.screens.info[id] = info
	s.screens.mu.Unlock()
	s.toViewers(id, func(v *screenViewer) { v.json("screen.info", infoPayload(v.streams[id], info)) })
}

// onAgentScreenConnect restarts capture for viewers that were waiting.
func (s *Server) onAgentScreenConnect(id string) {
	s.screens.mu.Lock()
	_, watched := s.screens.profile[id]
	s.screens.mu.Unlock()
	if watched {
		go s.syncCapture(id)
	}
}

func (s *Server) onAgentScreenDisconnect(id string) {
	s.screens.mu.Lock()
	delete(s.screens.info, id)
	s.screens.mu.Unlock()
	s.toViewers(id, func(v *screenViewer) {
		v.json("screen.error", map[string]any{"stream": v.streams[id], "error": "device offline"})
	})
	s.endRemote(id, "device disconnected")
}

// Remote control ---------------------------------------------------------------

type viewerRequest struct {
	Type     string               `json:"type"`
	DeviceID string               `json:"device_id"`
	Event    *protocol.InputEvent `json:"event"`
}

func (s *Server) viewerMessage(ctx context.Context, v *screenViewer, msg []byte) {
	var req viewerRequest
	if json.Unmarshal(msg, &req) != nil {
		return
	}
	if _, watching := v.streams[req.DeviceID]; !watching {
		return
	}
	switch req.Type {
	case "remote.start":
		if err := s.startRemote(ctx, v, req.DeviceID); err != nil {
			v.json("remote.error", map[string]any{"device_id": req.DeviceID, "error": err.Error()})
			return
		}
		v.json("remote.started", map[string]any{"device_id": req.DeviceID})
	case "remote.stop":
		s.endRemote(req.DeviceID, "operator ended the session")
	case "input":
		if req.Event == nil {
			return
		}
		s.screens.mu.Lock()
		sess := s.screens.sessions[req.DeviceID]
		owner := sess != nil && sess.viewer == v
		if owner {
			sess.lastInput = time.Now()
		}
		s.screens.mu.Unlock()
		if !owner {
			return // input only from the connection that owns the session
		}
		ictx, cancel := context.WithTimeout(ctx, 2*time.Second)
		s.agents.send(ictx, req.DeviceID, protocol.TypeInput, req.Event)
		cancel()
	case "keyframe":
		go s.requestKeyframe(req.DeviceID, false)
	}
}

func (s *Server) startRemote(ctx context.Context, v *screenViewer, id string) error {
	d, err := s.Devices.Get(ctx, id)
	if err != nil {
		return err
	}
	switch st := s.checkDevice(d, func(c protocol.Capabilities) bool { return c.Screen && c.Input }); st {
	case "":
	case StatusUnsupported:
		return fmt.Errorf("remote control is not supported on this device")
	default:
		return fmt.Errorf("device is %s", strings.ReplaceAll(st, "_", " "))
	}
	s.screens.mu.Lock()
	if cur := s.screens.sessions[id]; cur != nil {
		s.screens.mu.Unlock()
		if cur.viewer == v {
			return nil
		}
		return fmt.Errorf("already being controlled by %s", cur.operator)
	}
	now := time.Now()
	// Reserve before the round trip so two operators cannot both start.
	s.screens.sessions[id] = &remoteSession{viewer: v, operator: v.user, name: d.Name, started: now, lastInput: now}
	s.screens.mu.Unlock()

	res, err := s.agents.request(ctx, id, protocol.ActionRemoteBegin, protocol.RemoteParams{Operator: v.user}, commandTimeout)
	if out := withResult(ActionResult{}, res, err); out.Status != StatusOK {
		s.screens.mu.Lock()
		delete(s.screens.sessions, id)
		s.screens.mu.Unlock()
		msg := out.Error
		if msg == "" {
			msg = out.Status
		}
		s.Audit.Record(ctx, v.user, audit.ActionRemoteStart, d.Name, msg, audit.ResultFailure)
		return fmt.Errorf("%s", msg)
	}
	s.Audit.Record(ctx, v.user, audit.ActionRemoteStart, d.Name, "", "")
	return nil
}

// endRemote ends a device's session (if any), hides the client banner and
// records the duration.
func (s *Server) endRemote(id, reason string) {
	s.screens.mu.Lock()
	sess := s.screens.sessions[id]
	delete(s.screens.sessions, id)
	s.screens.mu.Unlock()
	if sess == nil {
		return
	}
	go s.agents.request(contextBG(), id, protocol.ActionRemoteEnd, nil, commandTimeout)
	dur := time.Since(sess.started).Round(time.Second)
	s.Audit.Record(contextBG(), sess.operator, audit.ActionRemoteEnd, sess.name,
		fmt.Sprintf("duration=%s reason=%s", dur, reason), "")
	sess.viewer.json("remote.ended", map[string]any{"device_id": id, "reason": reason})
}

// sweepRemote ends sessions without input for remoteIdleLimit.
func (s *Server) sweepRemote() {
	s.screens.mu.Lock()
	var idle []string
	for id, sess := range s.screens.sessions {
		if time.Since(sess.lastInput) > remoteIdleLimit {
			idle = append(idle, id)
		}
	}
	s.screens.mu.Unlock()
	for _, id := range idle {
		s.endRemote(id, "idle for 10 minutes")
	}
}
