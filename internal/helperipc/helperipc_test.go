package helperipc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	if err := w.JSON(TLock, LockRequest{Locked: true, Message: "Exam starts at 9"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Binary([]byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if err := w.JSON(TScreenStop, nil); err != nil {
		t.Fatal(err)
	}

	r := NewReader(&buf)
	f, err := r.Next()
	if err != nil || f.Kind != KindJSON || f.Type != TLock {
		t.Fatalf("frame 1: %+v %v", f, err)
	}
	var lr LockRequest
	if err := f.Decode(&lr); err != nil || !lr.Locked || lr.Message != "Exam starts at 9" {
		t.Fatalf("decode: %+v %v", lr, err)
	}
	f, err = r.Next()
	if err != nil || f.Kind != KindBinary || !bytes.Equal(f.Bin, []byte{1, 2, 3}) {
		t.Fatalf("frame 2: %+v %v", f, err)
	}
	f, err = r.Next()
	if err != nil || f.Type != TScreenStop || f.Decode(&lr) == nil {
		t.Fatalf("frame 3 (no data): %+v %v", f, err)
	}
	if _, err := r.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
}

func TestRejectsBadFrames(t *testing.T) {
	big := make([]byte, 5)
	big[0] = KindBinary
	binary.BigEndian.PutUint32(big[1:], MaxFrame+1)
	if _, err := NewReader(bytes.NewReader(big)).Next(); err == nil {
		t.Error("oversized frame accepted")
	}
	if _, err := NewReader(bytes.NewReader([]byte{9, 0, 0, 0, 0})).Next(); err == nil {
		t.Error("unknown kind accepted")
	}
	if _, err := NewReader(bytes.NewReader([]byte{KindBinary, 0, 0, 0, 10, 1})).Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated: %v", err)
	}
}
