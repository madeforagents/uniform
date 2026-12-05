package timeline

import (
	"math"
	"testing"
	"time"
)

func TestFrameAt(t *testing.T) {
	tl := Timeline{EpochNS: int64(10 * time.Second), StartFrame: 480, Rate: 48000}
	if got := tl.FrameAt(int64(10 * time.Second)); got != 480 {
		t.Fatalf("at epoch = %v, want 480", got)
	}
	if got := tl.FrameAt(int64(10*time.Second + 500*time.Millisecond)); got != 24480 {
		t.Fatalf("after 500ms = %v, want 24480", got)
	}
	if got := tl.HostAt(24480); got != int64(10*time.Second+500*time.Millisecond) {
		t.Fatalf("HostAt = %d", got)
	}
}

func TestRoundTrip(t *testing.T) {
	tl := Timeline{EpochNS: -123456789, StartFrame: 42, Rate: 44100}
	for _, frame := range []float64{42, 1000, 123456.5} {
		host := tl.HostAt(frame)
		got := tl.FrameAt(host)
		if math.Abs(got-frame) > 0.01 {
			t.Fatalf("frame %v -> %d -> %v", frame, host, got)
		}
	}
}

func TestInvalid(t *testing.T) {
	tl := Timeline{StartFrame: 7}
	if tl.Valid() {
		t.Fatal("zero rate is valid")
	}
	if got := tl.FrameAt(123); got != 7 {
		t.Fatalf("FrameAt = %v, want 7", got)
	}
}
