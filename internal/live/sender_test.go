package live

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestSenderReceiver(t *testing.T) {
	s, err := NewSender("127.0.0.1:0", 48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	r, err := NewReceiver(s.Addr(), 48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	deadline := time.Now().Add(2 * time.Second)
	for s.Count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.Count() == 0 {
		t.Fatal("sender never saw the registration")
	}

	// One 10 ms chunk: the sender must split it into two 5 ms datagrams.
	const frames = 480
	pcm := make([]byte, frames*2*2)
	for i := 0; i < frames; i++ {
		binary.LittleEndian.PutUint16(pcm[i*4:], uint16(i))
		binary.LittleEndian.PutUint16(pcm[i*4+2:], uint16(0xffff-i))
	}
	s.Send(pcm, 1_000_000)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if start, end := r.Range(); end-start >= frames {
			dst := make([]int16, 16) // 8 stereo frames
			if n := r.ReadAt(start, dst); n < 4 {
				t.Fatalf("ReadAt returned %d frames", n)
			}
			for i := 0; i < 4; i++ {
				if dst[i*2] != int16(i) {
					t.Fatalf("frame %d left = %d, want %d", i, dst[i*2], i)
				}
				if dst[i*2+1] != int16(uint16(0xffff-i)) {
					t.Fatalf("frame %d right = %d", i, dst[i*2+1])
				}
			}
			if st := r.Stats(); st.Packets != 2 {
				t.Fatalf("packets = %d, want 2", st.Packets)
			}
			if st := r.Stats(); st.Lost != 0 {
				t.Fatalf("lost = %d, want 0", st.Lost)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("receiver never got the audio")
}
