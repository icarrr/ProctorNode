// Package protocol defines the wire format shared by the agent and the console.
//
// Control traffic is JSON text frames carrying an Envelope. Bulk data (screen
// tiles, later) uses binary frames with a fixed FrameHeader.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

// Version is bumped on incompatible wire changes.
const Version = 1

// Message types.
const (
	TypeHello     = "hello"     // agent → console, first message after connect
	TypeHeartbeat = "heartbeat" // agent → console, carries Telemetry
	TypeWelcome   = "welcome"   // console → agent, reply to hello
	TypeError     = "error"
	TypeCommand   = "command" // console → agent; Envelope.ID correlates the Result
	TypeResult    = "result"  // agent → console, reply to a command (same ID)
	TypeEvent     = "event"   // agent → console, unsolicited status (progress, state)
	TypeInput     = "input"   // console → agent, remote-control input (no reply)

	TypeScreenAck = "screen.ack" // console → agent, ScreenAck (only if Welcome.ScreenAck)
)

// Command actions.
const (
	ActionRestart   = "power.restart"
	ActionShutdown  = "power.shutdown"
	ActionProcesses = "processes.list"
	ActionFileFetch = "file.fetch"
	ActionLockSet   = "lock.set"
	ActionKeepAwake = "power.keep_awake" // KeepAwakeParams
	ActionNotify    = "notify.show"      // NotifyParams; replies LockResult

	ActionScreenStart    = "screen.start" // ScreenParams
	ActionScreenStop     = "screen.stop"
	ActionScreenKeyframe = "screen.keyframe"
	ActionRemoteBegin    = "remote.begin" // RemoteParams
	ActionRemoteEnd      = "remote.end"

	ActionPolicySet = "policy.set" // Policy

	ActionAgentUpdate = "agent.update" // AgentUpdateParams
)

// AgentUpdateParams asks a native agent to replace its own binary with the
// build the console serves at Path (joined with the agent's server URL, so
// the agent only ever downloads from the console it is pinned to).
//
// A ChromeOS extension can't replace itself: it gets only Version, opens the
// console's update page, and reloads once someone has copied in the new files.
type AgentUpdateParams struct {
	Path    string `json:"path,omitempty"`    // native: e.g. /install/agent/linux-amd64
	SHA256  string `json:"sha256,omitempty"`  // native: hex, of the new binary
	Version string `json:"version,omitempty"` // chromeos: extension version the console hands out
}

// AgentUpdateFailed reports an update that failed after it was accepted.
type AgentUpdateFailed struct {
	Error string `json:"error"`
}

// Policy modes.
const (
	PolicyBlocklist = "blocklist" // listed apps raise alerts
	PolicyAllowlist = "allowlist" // anything the student runs that is not listed raises alerts
)

// Policy is the application rule set of a running exam (PRD §14–15).
// Active is false outside the Running phase: the agent keeps the policy but
// does not raise alerts. An empty Policy (ExamID 0) clears it.
type Policy struct {
	ExamID int64    `json:"exam_id"`
	Active bool     `json:"active"`
	Mode   string   `json:"mode"`
	Apps   []string `json:"apps"`           // process name globs, case-insensitive; "chrome" also matches "chrome.exe"
	URLs   []string `json:"urls,omitempty"` // website host globs (browser agents, and Chrome/Edge on Windows)
}

// Violation is one rule breach reported by an agent.
type Violation struct {
	ExamID int64  `json:"exam_id"`
	Kind   string `json:"kind"`   // "blocked_app" | "unlisted_app" | "blocked_url" | "unlisted_url"
	Name   string `json:"name"`   // process name or URL host
	Detail string `json:"detail"` // e.g. "pid 4120, user student"
}

// ScreenParams sets the capture profile.
type ScreenParams struct {
	Width   int `json:"width"`
	FPS     int `json:"fps"`
	Quality int `json:"quality"`
}

// RemoteParams starts a remote-assistance session; the client shows a banner
// naming the operator (PRD §7).
type RemoteParams struct {
	Operator string `json:"operator"`
}

// ScreenInfo describes the stream (sent on start and on size change).
type ScreenInfo struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Error  string `json:"error,omitempty"` // capture unavailable (secure desktop, no session…)
}

// Input event kinds.
const (
	InputMove  = "move"
	InputDown  = "down"
	InputUp    = "up"
	InputWheel = "wheel"
	InputKey   = "key"
)

// InputEvent is one mouse or keyboard event. X and Y are 0..1 relative to
// the captured screen; Code is a KeyboardEvent.code ("KeyA", "Enter"…).
type InputEvent struct {
	Kind   string  `json:"kind"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	Button int     `json:"button,omitempty"` // 0 left, 1 middle, 2 right
	Delta  int     `json:"delta,omitempty"`  // wheel notches, positive = up
	Code   string  `json:"code,omitempty"`
	Down   bool    `json:"down,omitempty"` // key events
}

// LockParams is the desired lock state (lock.set).
// KeepAwakeParams holds or releases the OS keep-awake request (no sleep,
// no screen dimming or idle lock).
type KeepAwakeParams struct {
	On bool `json:"on"`
}

// NotifyParams is a short message shown on top of the student's screen for a few seconds.
type NotifyParams struct {
	Text string `json:"text"`
}

type LockParams struct {
	Locked  bool   `json:"locked"`
	Message string `json:"message,omitempty"`
}

// LockResult reports whether lock.set took effect immediately.
type LockResult struct {
	Applied bool   `json:"applied"`        // overlay state changed now
	Note    string `json:"note,omitempty"` // why not, e.g. "no user logged in"
}

// Event kinds (Envelope type "event", payload Event).
const (
	EventFileProgress    = "file.progress"
	EventScreenInfo      = "screen.info"
	EventPolicyViolation = "policy.violation"    // Violation
	EventUpdateFailed    = "agent.update_failed" // AgentUpdateFailed
)

// Event is an unsolicited agent → console notification.
type Event struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data,omitempty"`
}

// NewEvent builds an Event with data marshalled to JSON.
func NewEvent(kind string, data any) Event {
	e := Event{Kind: kind}
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			e.Data = b
		}
	}
	return e
}

// FileFetch tells the agent to download a transfer from the console.
type FileFetch struct {
	TransferID int64  `json:"transfer_id"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	DestDir    string `json:"dest_dir,omitempty"` // "" = agent default
}

// Transfer target statuses.
const (
	TransferQueued      = "queued"
	TransferSent        = "sent"
	TransferDownloading = "downloading"
	TransferDone        = "done"
	TransferFailed      = "failed"
)

// FileProgress reports a download's state.
type FileProgress struct {
	TransferID int64  `json:"transfer_id"`
	Status     string `json:"status"`
	Bytes      int64  `json:"bytes"`
	Error      string `json:"error,omitempty"`
	Path       string `json:"path,omitempty"` // final location, when done
}

// Result codes for failed commands.
const (
	CodeUnsupported = "unsupported" // agent/platform cannot do this
	CodeBadRequest  = "bad_request"
	CodeError       = "error"
)

// Command asks the agent to do something.
type Command struct {
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Result answers a Command.
type Result struct {
	OK    bool            `json:"ok"`
	Code  string          `json:"code,omitempty"`
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ResultOK builds a successful Result with optional data.
func ResultOK(data any) Result {
	r := Result{OK: true}
	if data != nil {
		if b, err := json.Marshal(data); err == nil {
			r.Data = b
		}
	}
	return r
}

// ResultError builds a failed Result.
func ResultError(code string, err error) Result {
	return Result{Code: code, Error: err.Error()}
}

// ProcessInfo is one entry of a processes.list result.
type ProcessInfo struct {
	PID  int32   `json:"pid"`
	Name string  `json:"name"`
	User string  `json:"user"`
	CPU  float64 `json:"cpu"` // percent of total CPU capacity over the sample window
	RSS  uint64  `json:"rss"` // resident memory, bytes
}

// Envelope wraps every JSON message.
type Envelope struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"` // request/response correlation
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Encode builds an Envelope with payload v marshalled to JSON.
func Encode(typ, id string, v any) ([]byte, error) {
	env := Envelope{Type: typ, ID: id}
	if v != nil {
		p, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("encode %s payload: %w", typ, err)
		}
		env.Payload = p
	}
	return json.Marshal(env)
}

// Decode parses an Envelope. Use DecodePayload to unpack the payload.
func Decode(b []byte) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return env, fmt.Errorf("decode envelope: %w", err)
	}
	if env.Type == "" {
		return env, errors.New("decode envelope: missing type")
	}
	return env, nil
}

// DecodePayload unmarshals the envelope payload into v.
func (e Envelope) DecodePayload(v any) error {
	if len(e.Payload) == 0 {
		return fmt.Errorf("%s: empty payload", e.Type)
	}
	if err := json.Unmarshal(e.Payload, v); err != nil {
		return fmt.Errorf("%s payload: %w", e.Type, err)
	}
	return nil
}

// Capabilities is what an agent can do on its platform (PRD §32–33).
// The console only offers features the agent reports.
type Capabilities struct {
	Monitoring   bool `json:"monitoring"`
	Processes    bool `json:"processes"`
	Lock         bool `json:"lock"`
	Power        bool `json:"power"` // restart + shutdown
	FileTransfer bool `json:"file_transfer"`
	Screen       bool `json:"screen"`
	Input        bool `json:"input"`
	Clipboard    bool `json:"clipboard"`
	KeepAwake    bool `json:"keep_awake"`            // can hold off sleep and screen dimming
	SelfUpdate   bool `json:"self_update,omitempty"` // can replace its own binary (agent.update)
	Notify       bool `json:"notify,omitempty"`      // can show a message banner (notify.show)
}

// Hello is sent by the agent right after the WebSocket opens.
type Hello struct {
	ProtocolVersion int          `json:"protocol_version"`
	AgentVersion    string       `json:"agent_version"`
	AgentType       string       `json:"agent_type"` // "native" | "chromeos"
	Hostname        string       `json:"hostname"`
	OS              string       `json:"os"`         // windows | linux | darwin | chromeos
	OSVersion       string       `json:"os_version"` // e.g. "Windows 11 Pro 23H2"
	Arch            string       `json:"arch"`
	Capabilities    Capabilities `json:"capabilities"`
	BinarySHA256    string       `json:"binary_sha256,omitempty"` // of the running executable (native agent)
}

// Telemetry is the heartbeat payload.
type Telemetry struct {
	CPUPercent    float64 `json:"cpu"`
	MemPercent    float64 `json:"mem"`
	DiskPercent   float64 `json:"disk"`
	UptimeSeconds uint64  `json:"uptime"`
	User          string  `json:"user,omitempty"`      // logged-in desktop user
	Locked        bool    `json:"locked"`              // lock overlay is showing
	Awake         bool    `json:"awake,omitempty"`     // keep-awake request is held
	LockNote      string  `json:"lock_note,omitempty"` // why a desired lock is not showing

	// Health (PRD §34 MVP 4).
	Time       int64    `json:"time,omitempty"`       // agent clock, unix ms (console computes skew)
	Helper     bool     `json:"helper"`               // desktop helper running in a user session
	DiskFreeGB float64  `json:"disk_free_gb"`         // free space on the system disk
	Violations []string `json:"violations,omitempty"` // app names currently breaking the exam policy
}

// Welcome is the console's reply to Hello.
type Welcome struct {
	DeviceName        string `json:"device_name"`
	Approved          bool   `json:"approved"`
	HeartbeatInterval int    `json:"heartbeat_interval"`   // seconds
	StopHash          string `json:"stop_hash,omitempty"`  // SHA-256 of the code that stopping the agent takes
	ScreenAck         bool   `json:"screen_ack,omitempty"` // the console acks screen data, so the agent can pace it
}

// ScreenAckEvery is how many bytes of binary messages the console receives
// between two acks.
const ScreenAckEvery = 32 << 10

// ScreenAck tells the agent how much screen data arrived.
type ScreenAck struct {
	Bytes int64 `json:"bytes"` // total of all binary messages on this connection
}

// ErrorPayload carries a machine-readable code and a human message.
type ErrorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Binary frames ---------------------------------------------------------------

// FrameKind identifies the content of a binary frame.
type FrameKind uint8

const (
	FrameScreenTile FrameKind = 1
)

// FrameHeaderSize is the encoded size of FrameHeader in bytes.
const FrameHeaderSize = 16

// FrameHeader prefixes every binary frame. Layout (big endian):
//
//	0  uint8  version
//	1  uint8  kind
//	2  uint16 stream id
//	4  uint32 sequence
//	8  uint16 x
//	10 uint16 y
//	12 uint16 width
//	14 uint16 height
type FrameHeader struct {
	Kind     FrameKind
	StreamID uint16
	Seq      uint32
	X, Y     uint16
	W, H     uint16
}

// MarshalBinary encodes the header into a FrameHeaderSize-byte slice.
func (h FrameHeader) MarshalBinary() []byte {
	b := make([]byte, FrameHeaderSize)
	b[0] = Version
	b[1] = byte(h.Kind)
	binary.BigEndian.PutUint16(b[2:], h.StreamID)
	binary.BigEndian.PutUint32(b[4:], h.Seq)
	binary.BigEndian.PutUint16(b[8:], h.X)
	binary.BigEndian.PutUint16(b[10:], h.Y)
	binary.BigEndian.PutUint16(b[12:], h.W)
	binary.BigEndian.PutUint16(b[14:], h.H)
	return b
}

// ParseFrame splits a binary frame into header and body.
func ParseFrame(b []byte) (FrameHeader, []byte, error) {
	var h FrameHeader
	if len(b) < FrameHeaderSize {
		return h, nil, fmt.Errorf("frame too short: %d bytes", len(b))
	}
	if b[0] != Version {
		return h, nil, fmt.Errorf("unsupported frame version %d", b[0])
	}
	h.Kind = FrameKind(b[1])
	h.StreamID = binary.BigEndian.Uint16(b[2:])
	h.Seq = binary.BigEndian.Uint32(b[4:])
	h.X = binary.BigEndian.Uint16(b[8:])
	h.Y = binary.BigEndian.Uint16(b[10:])
	h.W = binary.BigEndian.Uint16(b[12:])
	h.H = binary.BigEndian.Uint16(b[14:])
	return h, b[FrameHeaderSize:], nil
}
