// Package proto is the wire format of Uniform: length-prefixed frames with
// JSON control messages and binary PCM audio.
package proto

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Frame types. Client to server: Hello, Ping. Server to client: Welcome,
// Pong, Start, Audio, Stop.
const (
	TypeHello byte = iota + 1
	TypeWelcome
	TypePing
	TypePong
	TypeStart
	TypeAudio
	TypeStop
)

// MaxFrameSize is the largest payload ReadFrame accepts. A 20 ms chunk of
// 48 kHz stereo 16-bit audio is 3,840 bytes, so this is generous.
const MaxFrameSize = 1 << 20

var (
	ErrFrameTooLarge = errors.New("proto: frame too large")
	ErrBadAudio      = errors.New("proto: bad audio payload")
)

// Hello is the first message a client sends.
type Hello struct {
	Name string `json:"name"`
}

// Welcome answers Hello before any clock samples. Live tells the client that
// the host is streaming a low-latency live speaker feed instead of a
// synchronized session, and LivePort is the UDP port that feed arrives on.
type Welcome struct {
	Name       string `json:"name"`
	SessionID  string `json:"sessionId,omitempty"`
	SampleRate int    `json:"sampleRate"`
	Channels   int    `json:"channels"`
	Live       bool   `json:"live,omitempty"`
	LivePort   int    `json:"livePort,omitempty"`
}

// Ping starts a four-timestamp exchange. T0 is the client's clock.
type Ping struct {
	T0 int64 `json:"t0"`
}

// Pong carries the server's receive and send times.
type Pong struct {
	T0 int64 `json:"t0"`
	T1 int64 `json:"t1"`
	T2 int64 `json:"t2"`
}

// Start binds a session timeline: frame StartFrame is heard at EpochNS on
// the host clock. Audio that follows belongs to that timeline.
type Start struct {
	EpochNS    int64 `json:"epochNs"`
	StartFrame int64 `json:"startFrame"`
	SampleRate int   `json:"sampleRate"`
	Channels   int   `json:"channels"`
	Prebuffer  int64 `json:"prebufferMs"`
}

// Audio is one chunk of interleaved 16-bit PCM. FirstFrame is its absolute
// position in the session timeline; HostNS is when that frame is scheduled
// to be heard on the host clock.
type Audio struct {
	FirstFrame int64
	HostNS     int64
	Samples    []int16
}

// Stop ends the current session.
type Stop struct {
	Reason string `json:"reason,omitempty"`
}

// WriteFrame writes a type, a big-endian uint32 length and the payload.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrameSize {
		return ErrFrameTooLarge
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if err := writeAll(w, hdr[:]); err != nil {
		return err
	}
	return writeAll(w, payload)
}

// ReadFrame reads one frame, rejecting payloads over MaxFrameSize.
func ReadFrame(r io.Reader) (typ byte, payload []byte, err error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > MaxFrameSize {
		return 0, nil, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, n)
	}
	payload = make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return hdr[0], payload, nil
}

// EncodeJSON returns a framed JSON control message.
func EncodeJSON(typ byte, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, typ, body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteJSON writes a framed JSON control message.
func WriteJSON(w io.Writer, typ byte, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, typ, body)
}

// DecodeJSON decodes a control payload.
func DecodeJSON[T any](payload []byte) (T, error) {
	var v T
	if len(payload) == 0 {
		return v, errors.New("proto: empty control payload")
	}
	if err := json.Unmarshal(payload, &v); err != nil {
		return v, err
	}
	return v, nil
}

// EncodeAudio returns a framed audio chunk.
func EncodeAudio(a Audio) ([]byte, error) {
	body, err := MarshalAudio(a)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, TypeAudio, body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// MarshalAudio encodes an audio chunk: first frame, host time, then
// little-endian interleaved int16 samples.
func MarshalAudio(a Audio) ([]byte, error) {
	if a.FirstFrame < 0 {
		return nil, fmt.Errorf("%w: negative first frame", ErrBadAudio)
	}
	b := make([]byte, 16+len(a.Samples)*2)
	binary.BigEndian.PutUint64(b[0:8], uint64(a.FirstFrame))
	binary.BigEndian.PutUint64(b[8:16], uint64(a.HostNS))
	for i, s := range a.Samples {
		binary.LittleEndian.PutUint16(b[16+i*2:], uint16(s))
	}
	return b, nil
}

// UnmarshalAudio decodes a MarshalAudio payload.
func UnmarshalAudio(b []byte) (Audio, error) {
	if len(b) < 16 || (len(b)-16)%2 != 0 {
		return Audio{}, ErrBadAudio
	}
	a := Audio{
		FirstFrame: int64(binary.BigEndian.Uint64(b[0:8])),
		HostNS:     int64(binary.BigEndian.Uint64(b[8:16])),
		Samples:    make([]int16, (len(b)-16)/2),
	}
	for i := range a.Samples {
		a.Samples[i] = int16(binary.LittleEndian.Uint16(b[16+i*2:]))
	}
	return a, nil
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
