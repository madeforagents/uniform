package live

import "testing"

func TestAudioPacketRoundTrip(t *testing.T) {
	pcm := make([]byte, 240*2*2)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	pkt := appendAudio(nil, 42, 123456789, 2, 240, pcm)
	if len(pkt) != AudioHeaderSize+len(pcm) {
		t.Fatalf("packet is %d bytes, want %d", len(pkt), AudioHeaderSize+len(pcm))
	}
	seq, hostNS, channels, frames, got, ok := parseAudio(pkt)
	if !ok {
		t.Fatal("parseAudio rejected a packet it built")
	}
	if seq != 42 || hostNS != 123456789 || channels != 2 || frames != 240 {
		t.Fatalf("header mismatch: seq=%d hostNS=%d channels=%d frames=%d", seq, hostNS, channels, frames)
	}
	if len(got) != len(pcm) {
		t.Fatalf("payload is %d bytes, want %d", len(got), len(pcm))
	}
	for i := range pcm {
		if got[i] != pcm[i] {
			t.Fatalf("payload byte %d = %d, want %d", i, got[i], pcm[i])
		}
	}
}

func TestParseAudioRejectsBadPackets(t *testing.T) {
	cases := [][]byte{
		nil,
		make([]byte, AudioHeaderSize-1),
		append([]byte("XXXX"), make([]byte, AudioHeaderSize-4)...),
	}
	for _, b := range cases {
		if _, _, _, _, _, ok := parseAudio(b); ok {
			t.Fatalf("parseAudio accepted %d bytes", len(b))
		}
	}

	pkt := appendAudio(nil, 1, 0, 2, 240, make([]byte, 240*2*2))
	pkt[5] = 9 // unsupported channel count
	if _, _, _, _, _, ok := parseAudio(pkt); ok {
		t.Fatal("parseAudio accepted 9 channels")
	}
	if _, _, _, _, _, ok := parseAudio(pkt[:len(pkt)-1]); ok {
		t.Fatal("parseAudio accepted a truncated payload")
	}
}

func TestRegisterPacketRoundTrip(t *testing.T) {
	token := Token{1, 2, 3, 4, 5, 6, 7, 8}
	pkt := RegisterPacket(token)
	if len(pkt) != RegisterSize {
		t.Fatalf("register is %d bytes, want %d", len(pkt), RegisterSize)
	}
	got, ok := parseRegister(pkt)
	if !ok || got != token {
		t.Fatalf("parseRegister = %v, %v; want %v, true", got, ok, token)
	}
	if _, ok := parseRegister(pkt[:RegisterSize-1]); ok {
		t.Fatal("parseRegister accepted a truncated packet")
	}
}

func TestFrameForRebasesOnJumps(t *testing.T) {
	r := &Receiver{frames: 240}
	frame, reset := r.frameFor(100)
	if frame != 0 || reset {
		t.Fatalf("first packet = (%d, %v), want (0, false)", frame, reset)
	}
	frame, reset = r.frameFor(101)
	if frame != 240 || reset {
		t.Fatalf("second packet = (%d, %v), want (240, false)", frame, reset)
	}
	if r.lost != 0 {
		t.Fatalf("lost = %d, want 0", r.lost)
	}
	frame, reset = r.frameFor(104)
	if frame != 4*240 || reset {
		t.Fatalf("fourth packet = (%d, %v), want (%d, false)", frame, reset, 4*240)
	}
	if r.lost != 2 {
		t.Fatalf("lost = %d, want 2", r.lost)
	}

	// A jump far ahead means a new stream.
	frame, reset = r.frameFor(5000)
	if frame != 0 || !reset {
		t.Fatalf("rebase = (%d, %v), want (0, true)", frame, reset)
	}

	// A large backward jump is also a new stream.
	frame, reset = r.frameFor(1)
	if frame != 0 || !reset {
		t.Fatalf("backward rebase = (%d, %v), want (0, true)", frame, reset)
	}
}

func TestPacketFrames(t *testing.T) {
	if got := packetFrames(48000); got != 240 {
		t.Fatalf("packetFrames(48000) = %d, want 240", got)
	}
	if got := packetFrames(44100); got != 220 {
		t.Fatalf("packetFrames(44100) = %d, want 220", got)
	}
	if got := packetFrames(0); got != 240 {
		t.Fatalf("packetFrames(0) = %d, want 240", got)
	}
}
