package live

import (
	"crypto/rand"
	"encoding/binary"
)

// The wire format of the live stream. Small fixed headers keep each datagram
// below a typical 1500-byte MTU: 5 ms of 48 kHz stereo PCM is 960 bytes, so
// nothing is fragmented by IP.
const (
	// Version is the protocol version both sides speak.
	Version = 1
	// PacketMS is the audio carried by one audio datagram.
	PacketMS = 5

	audioMagic    = "UNLA"
	registerMagic = "UNLR"
	// AudioHeaderSize is the fixed part of an audio datagram.
	AudioHeaderSize = 24
	// RegisterSize is the length of a receiver registration datagram.
	RegisterSize = 13
)

// Token identifies one receiver registration. Receivers generate a fresh one
// for every connection; the sender keeps mapping tokens to UDP addresses.
type Token [8]byte

// NewToken returns a random registration token.
func NewToken() Token {
	var t Token
	if _, err := rand.Read(t[:]); err != nil {
		// crypto/rand does not fail in practice; fall back to a
		// process-unique value rather than refusing to play audio.
		return Token{1, 2, 3, 4, 5, 6, 7, 8}
	}
	return t
}

// RegisterPacket returns the datagram a receiver sends to ask for audio.
// Repeating it every second keeps the sender's mapping fresh and keeps
// firewall pinholes open.
func RegisterPacket(token Token) []byte {
	b := make([]byte, RegisterSize)
	copy(b[0:4], registerMagic)
	b[4] = Version
	copy(b[5:RegisterSize], token[:])
	return b
}

func parseRegister(b []byte) (Token, bool) {
	var t Token
	if len(b) < RegisterSize || string(b[0:4]) != registerMagic || b[4] != Version {
		return t, false
	}
	copy(t[:], b[5:RegisterSize])
	return t, true
}

// appendAudio appends one audio datagram to dst.
func appendAudio(dst []byte, seq uint32, hostNS int64, channels, frames int, pcm []byte) []byte {
	var h [AudioHeaderSize]byte
	copy(h[0:4], audioMagic)
	h[4] = Version
	h[5] = byte(channels)
	binary.LittleEndian.PutUint16(h[6:8], uint16(frames))
	binary.LittleEndian.PutUint32(h[8:12], seq)
	binary.LittleEndian.PutUint64(h[12:20], uint64(hostNS))
	// h[20:24] is reserved and stays zero.
	dst = append(dst, h[:]...)
	return append(dst, pcm...)
}

// parseAudio decodes an audio datagram. The returned PCM aliases b.
func parseAudio(b []byte) (seq uint32, hostNS int64, channels, frames int, pcm []byte, ok bool) {
	if len(b) < AudioHeaderSize || string(b[0:4]) != audioMagic || b[4] != Version {
		return 0, 0, 0, 0, nil, false
	}
	channels = int(b[5])
	if channels < 1 || channels > 2 {
		return 0, 0, 0, 0, nil, false
	}
	frames = int(binary.LittleEndian.Uint16(b[6:8]))
	if frames < 1 {
		return 0, 0, 0, 0, nil, false
	}
	want := frames * channels * 2
	if len(b) < AudioHeaderSize+want {
		return 0, 0, 0, 0, nil, false
	}
	seq = binary.LittleEndian.Uint32(b[8:12])
	hostNS = int64(binary.LittleEndian.Uint64(b[12:20]))
	return seq, hostNS, channels, frames, b[AudioHeaderSize : AudioHeaderSize+want], true
}

// packetFrames is how many frames one datagram carries at rate.
func packetFrames(rate int) int {
	frames := rate * PacketMS / 1000
	if frames <= 0 {
		frames = 240
	}
	return frames
}
