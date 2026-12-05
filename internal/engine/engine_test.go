package engine_test

import (
	"context"
	"os"
	"testing"
	"time"

	"uniform/internal/engine"
)

func TestClock(t *testing.T) {
	c, err := engine.NewClock()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	a := c.Now()
	time.Sleep(10 * time.Millisecond)
	b := c.Now()
	if b <= a {
		t.Fatalf("clock did not advance: %d then %d", a, b)
	}
}

func TestPlayerStarts(t *testing.T) {
	p, err := engine.NewPlayer()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })

	const rate = 48000
	if err := p.Configure(rate, 2, 500); err != nil {
		t.Fatal(err)
	}
	c, err := engine.NewClock()
	if err != nil {
		t.Skip("native clock not built")
	}
	p.SetTimeline(c.Now()+int64(100*time.Millisecond), 0)
	if _, err := p.Push(0, make([]byte, rate*4)); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	st := p.Stats()
	if !st.Playing {
		t.Fatal("player is not playing")
	}
	if st.BufferedFrames <= 0 {
		t.Fatalf("no buffered frames: %+v", st)
	}
}

func TestCapturerYieldsChunks(t *testing.T) {
	if os.Getenv("UNIFORM_AUDIO_TEST") == "" {
		t.Skip("set UNIFORM_AUDIO_TEST=1 to capture system audio")
	}
	c, err := engine.NewCapturer()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got := 0
	for chunk, err := range c.Chunks(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		if len(chunk.Samples) == 0 {
			continue
		}
		got++
		if got >= 3 {
			break
		}
	}
	if got == 0 {
		t.Fatal("capturer yielded no chunks")
	}
}
