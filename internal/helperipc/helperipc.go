// Package helperipc is the wire format between the agent service and its
// session helper, carried over the helper's stdin/stdout.
//
// Every frame is: 1 byte kind, 4 bytes big-endian length, payload.
// KindJSON payloads are {"t": type, "d": data}; KindBinary payloads are raw
// bytes (screen tiles, already wrapped in a protocol.FrameHeader).
package helperipc

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/icarrr/proctornode/internal/protocol"
)

// Frame kinds.
const (
	KindJSON   byte = 1
	KindBinary byte = 2
)

// MaxFrame bounds a single frame (a full-screen keyframe of JPEG tiles fits easily).
const MaxFrame = 16 << 20

// Message types, service → helper.
const (
	TLock         = "lock"         // LockRequest
	TScreenStart  = "screen.start" // ScreenRequest
	TScreenStop   = "screen.stop"
	TKeyframe     = "screen.keyframe"
	TRemoteBegin  = "remote.begin" // RemoteRequest
	TRemoteEnd    = "remote.end"
	TInput        = "input"         // protocol.InputEvent
	TKeepAwake    = "keep_awake"    // protocol.KeepAwakeParams
	TNotify       = "notify"        // protocol.NotifyParams
	TWatchSites   = "sites.watch"   // WatchSites
	TRefreshSites = "sites.refresh" // make open browsers reload the website rules
)

// Message types, helper → service.
const (
	THello      = "hello"       // Hello
	TLockState  = "lock.state"  // LockState
	TScreenInfo = "screen.info" // protocol.ScreenInfo
	TLog        = "log"         // LogLine
	TSites      = "sites"       // Sites
)

// Caps are the desktop features the helper can provide in this session.
type Caps struct {
	Lock   bool `json:"lock"`
	Screen bool `json:"screen"`
	Input  bool `json:"input"`
}

// Hello is the helper's first message.
type Hello struct {
	Caps Caps   `json:"caps"`
	User string `json:"user"`
	PID  int    `json:"pid"`
}

// LockRequest asks the helper to show or hide the lock overlay.
type LockRequest struct {
	Locked  bool   `json:"locked"`
	Message string `json:"message,omitempty"`
}

// LockState reports the overlay's actual state.
type LockState struct {
	Locked bool   `json:"locked"`
	Error  string `json:"error,omitempty"`
}

// ScreenRequest starts (or retunes) screen capture.
type ScreenRequest = protocol.ScreenParams

// RemoteRequest starts a remote-assistance session (shows the banner).
type RemoteRequest = protocol.RemoteParams

// WatchSites turns reporting of blocked websites on (exam running) or off.
type WatchSites struct {
	On bool `json:"on"`
}

// Sites lists the hosts whose "blocked" page a browser window shows now.
type Sites struct {
	Hosts []string `json:"hosts"`
}

// LogLine forwards helper diagnostics to the service log.
type LogLine struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

type jsonFrame struct {
	T string          `json:"t"`
	D json.RawMessage `json:"d,omitempty"`
}

// Writer writes frames; safe for concurrent use.
type Writer struct {
	mu sync.Mutex
	w  *bufio.Writer
}

func NewWriter(w io.Writer) *Writer { return &Writer{w: bufio.NewWriter(w)} }

// JSON sends a typed message.
func (w *Writer) JSON(t string, v any) error {
	f := jsonFrame{T: t}
	if v != nil {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		f.D = b
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return w.frame(KindJSON, b)
}

// Binary sends raw bytes.
func (w *Writer) Binary(b []byte) error { return w.frame(KindBinary, b) }

func (w *Writer) frame(kind byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame too large: %d bytes", len(payload))
	}
	var hdr [5]byte
	hdr[0] = kind
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.w.Write(payload); err != nil {
		return err
	}
	return w.w.Flush()
}

// Frame is one decoded frame.
type Frame struct {
	Kind byte
	Type string          // KindJSON only
	Data json.RawMessage // KindJSON only
	Bin  []byte          // KindBinary only
}

// Decode unmarshals a JSON frame's data.
func (f Frame) Decode(v any) error {
	if len(f.Data) == 0 {
		return errors.New(f.Type + ": empty data")
	}
	return json.Unmarshal(f.Data, v)
}

// Reader reads frames; not safe for concurrent use.
type Reader struct {
	r *bufio.Reader
}

func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 64<<10)} }

// Next returns the next frame, or io.EOF when the peer closed the pipe.
func (r *Reader) Next() (Frame, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r.r, hdr[:]); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrame {
		return Frame{}, fmt.Errorf("frame too large: %d bytes", n)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r.r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return Frame{}, err
	}
	switch hdr[0] {
	case KindJSON:
		var jf jsonFrame
		if err := json.Unmarshal(payload, &jf); err != nil {
			return Frame{}, fmt.Errorf("bad json frame: %w", err)
		}
		return Frame{Kind: KindJSON, Type: jf.T, Data: jf.D}, nil
	case KindBinary:
		return Frame{Kind: KindBinary, Bin: payload}, nil
	}
	return Frame{}, fmt.Errorf("unknown frame kind %d", hdr[0])
}
