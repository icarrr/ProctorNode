package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	in := Telemetry{CPUPercent: 12.5, MemPercent: 40, DiskPercent: 63, UptimeSeconds: 3600}
	b, err := Encode(TypeHeartbeat, "abc", in)
	if err != nil {
		t.Fatal(err)
	}
	env, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if env.Type != TypeHeartbeat || env.ID != "abc" {
		t.Fatalf("got type=%q id=%q", env.Type, env.ID)
	}
	var out Telemetry
	if err := env.DecodePayload(&out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, in) {
		t.Fatalf("got %+v want %+v", out, in)
	}
}

func TestCommandAndResultRoundTrip(t *testing.T) {
	b, err := Encode(TypeCommand, "req-1", Command{Action: ActionRestart})
	if err != nil {
		t.Fatal(err)
	}
	env, _ := Decode(b)
	var cmd Command
	if err := env.DecodePayload(&cmd); err != nil || cmd.Action != ActionRestart || env.ID != "req-1" {
		t.Fatalf("command: %+v id=%s err=%v", cmd, env.ID, err)
	}

	ok := ResultOK([]ProcessInfo{{PID: 4, Name: "System"}})
	var procs []ProcessInfo
	if !ok.OK || json.Unmarshal(ok.Data, &procs) != nil || procs[0].Name != "System" {
		t.Fatalf("ResultOK: %+v", ok)
	}
	bad := ResultError(CodeUnsupported, errors.New("nope"))
	if bad.OK || bad.Code != CodeUnsupported || bad.Error != "nope" {
		t.Fatalf("ResultError: %+v", bad)
	}
}

func TestDecodeRejectsMissingType(t *testing.T) {
	if _, err := Decode([]byte(`{"payload":{}}`)); err == nil {
		t.Fatal("expected error for missing type")
	}
	if _, err := Decode([]byte(`not json`)); err == nil {
		t.Fatal("expected error for invalid json")
	}
}

func TestDecodePayloadEmpty(t *testing.T) {
	env := Envelope{Type: TypeHello}
	var h Hello
	if err := env.DecodePayload(&h); err == nil {
		t.Fatal("expected error for empty payload")
	}
}

func TestFrameHeaderRoundTrip(t *testing.T) {
	h := FrameHeader{Kind: FrameScreenTile, StreamID: 7, Seq: 123456, X: 64, Y: 128, W: 64, H: 32}
	body := []byte("jpegdata")
	frame := append(h.MarshalBinary(), body...)

	got, gotBody, err := ParseFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if got != h {
		t.Fatalf("got %+v want %+v", got, h)
	}
	if !bytes.Equal(gotBody, body) {
		t.Fatalf("body mismatch: %q", gotBody)
	}
}

func TestParseFrameErrors(t *testing.T) {
	if _, _, err := ParseFrame(make([]byte, FrameHeaderSize-1)); err == nil {
		t.Fatal("expected short-frame error")
	}
	b := FrameHeader{}.MarshalBinary()
	b[0] = 99
	if _, _, err := ParseFrame(b); err == nil {
		t.Fatal("expected version error")
	}
}
