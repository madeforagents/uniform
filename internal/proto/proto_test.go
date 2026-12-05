package proto

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestJSONFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	want := Welcome{Name: "host", SessionID: "abc", SampleRate: 48000, Channels: 2}
	if err := WriteJSON(&buf, TypeWelcome, want); err != nil {
		t.Fatal(err)
	}
	typ, payload, err := ReadFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if typ != TypeWelcome {
		t.Fatalf("type = %d, want %d", typ, TypeWelcome)
	}
	got, err := DecodeJSON[Welcome](payload)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAudioRoundTrip(t *testing.T) {
	want := Audio{
		FirstFrame: 123456789,
		HostNS:     987654321,
		Samples:    []int16{0, 1, -1, 32767, -32768, 42},
	}
	payload, err := MarshalAudio(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalAudio(payload)
	if err != nil {
		t.Fatal(err)
	}
	if got.FirstFrame != want.FirstFrame || got.HostNS != want.HostNS {
		t.Fatalf("header = %d/%d, want %d/%d", got.FirstFrame, got.HostNS, want.FirstFrame, want.HostNS)
	}
	if len(got.Samples) != len(want.Samples) {
		t.Fatalf("samples = %v, want %v", got.Samples, want.Samples)
	}
	for i := range want.Samples {
		if got.Samples[i] != want.Samples[i] {
			t.Fatalf("sample %d = %d, want %d", i, got.Samples[i], want.Samples[i])
		}
	}
}

func TestReadFrameTooLarge(t *testing.T) {
	var buf bytes.Buffer
	var hdr [5]byte
	hdr[0] = TypeAudio
	hdr[1] = 0x01
	hdr[2] = 0
	hdr[3] = 0
	hdr[4] = 0
	buf.Write(hdr[:])
	_, _, err := ReadFrame(&buf)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v, want ErrFrameTooLarge", err)
	}
}

func TestReadFrameTruncated(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{TypeStop, 0, 0, 0, 10, 'x'})
	_, _, err := ReadFrame(&buf)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestBadAudio(t *testing.T) {
	for _, b := range [][]byte{nil, make([]byte, 15), make([]byte, 17)} {
		if _, err := UnmarshalAudio(b); !errors.Is(err, ErrBadAudio) {
			t.Fatalf("UnmarshalAudio(%d bytes) = %v, want ErrBadAudio", len(b), err)
		}
	}
}
