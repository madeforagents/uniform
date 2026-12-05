package jitter

import "testing"

func frames(start int16, n int) []int16 {
	out := make([]int16, n*2)
	for i := 0; i < n; i++ {
		out[2*i] = start + int16(i)
		out[2*i+1] = start + int16(i)
	}
	return out
}

func TestWriteRead(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(0, frames(1, 10))

	dst := make([]int16, 6*2)
	if n := b.ReadAt(0, dst); n != 6 {
		t.Fatalf("ReadAt = %d, want 6", n)
	}
	if dst[0] != 1 || dst[10] != 6 {
		t.Fatalf("dst = %v", dst)
	}
	if got := b.Stats().BufferedFrames; got != 10 {
		t.Fatalf("buffered = %d, want 10", got)
	}
	if start, end := b.Range(); start != 0 || end != 10 {
		t.Fatalf("range = [%d, %d), want [0, 10)", start, end)
	}
}

func TestGapIsSilence(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(10, frames(100, 5))

	dst := make([]int16, 10*2)
	if n := b.ReadAt(0, dst); n != 0 {
		t.Fatalf("ReadAt before buffer = %d, want 0", n)
	}
	for i, v := range dst {
		if v != 0 {
			t.Fatalf("dst[%d] = %d, want silence", i, v)
		}
	}

	dst = make([]int16, 10*2)
	if n := b.ReadAt(8, dst); n != 5 {
		t.Fatalf("ReadAt spanning start = %d, want 5", n)
	}
	if dst[0] != 0 || dst[2] != 0 || dst[4] != 100 || dst[6] != 101 {
		t.Fatalf("dst = %v", dst)
	}
}

func TestGapFilled(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(0, []int16{1, 1, 2, 2})
	b.Write(4, []int16{5, 5, 6, 6})

	dst := make([]int16, 6*2)
	if n := b.ReadAt(0, dst); n != 6 {
		t.Fatalf("ReadAt = %d, want 6", n)
	}
	want := []int16{1, 1, 2, 2, 0, 0, 0, 0, 5, 5, 6, 6}
	for i := range want {
		if dst[i] != want[i] {
			t.Fatalf("dst = %v, want %v", dst, want)
		}
	}
	if b.Stats().Gaps != 1 {
		t.Fatalf("gaps = %d, want 1", b.Stats().Gaps)
	}
}

func TestOverlapOverwrites(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(0, frames(1, 10))
	b.Write(5, frames(100, 10))

	dst := make([]int16, 15*2)
	b.ReadAt(0, dst)
	// Frames 0..4 from the first write, 5..14 from the second.
	for i := 0; i < 5; i++ {
		if dst[2*i] != int16(1+i) {
			t.Fatalf("frame %d = %d, want %d", i, dst[2*i], 1+i)
		}
	}
	for i := 5; i < 15; i++ {
		if dst[2*i] != int16(100+i-5) {
			t.Fatalf("frame %d = %d, want %d", i, dst[2*i], 100+i-5)
		}
	}
}

func TestLateChunkDropped(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(100, frames(1, 10))
	b.Write(50, frames(2, 10))
	if got := b.Stats().LateChunks; got != 1 {
		t.Fatalf("late = %d, want 1", got)
	}
	if got := b.Stats().BufferedFrames; got != 10 {
		t.Fatalf("buffered = %d, want 10", got)
	}
}

func TestOverlapBeforeStartTrims(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(100, frames(1, 10))
	// Frames 95..99 are before the buffer; 100..104 overwrite.
	b.Write(95, frames(200, 10))

	dst := make([]int16, 10*2)
	if n := b.ReadAt(100, dst); n != 10 {
		t.Fatalf("ReadAt = %d, want 10", n)
	}
	if dst[0] != 205 {
		t.Fatalf("frame 100 = %d, want 205", dst[0])
	}
	if dst[18] != 10 {
		t.Fatalf("frame 109 = %d, want 10", dst[18])
	}
}

func TestCapacityTrimsOldFrames(t *testing.T) {
	b := New(100, 2, 1) // 100 frames
	b.Write(0, frames(1, 250))
	if got := b.Stats().BufferedFrames; got != 100 {
		t.Fatalf("buffered = %d, want 100", got)
	}
	if got := b.StartFrame(); got != 150 {
		t.Fatalf("start = %d, want 150", got)
	}
	dst := make([]int16, 2)
	if n := b.ReadAt(150, dst); n != 1 {
		t.Fatalf("ReadAt = %d, want 1", n)
	}
	if dst[0] != 151 {
		t.Fatalf("frame 150 = %d, want 151", dst[0])
	}
}

func TestReset(t *testing.T) {
	b := New(48000, 2, 2)
	b.Write(0, frames(1, 10))
	b.ReadAt(0, make([]int16, 4))
	b.Reset()
	if got := b.Stats(); got.BufferedFrames != 0 || got.Writes != 0 || got.Underruns != 0 {
		t.Fatalf("stats after reset = %+v", got)
	}
}
