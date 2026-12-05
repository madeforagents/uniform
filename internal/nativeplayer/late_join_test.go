package nativeplayer_test

import (
	"context"
	"testing"
	"time"

	"uniform/internal/client"
	"uniform/internal/clock"
	"uniform/internal/engine"
	"uniform/internal/host"
	"uniform/internal/nativeplayer"
)

// TestLateJoinPlays checks a client that joins a session after its epoch.
// Its frames are far beyond the native ring's start, and it must still
// play, aligned with the client that was there from the start.
func TestLateJoinPlays(t *testing.T) {
	clk, err := engine.NewClock()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	// The host's clock is three seconds ahead, so the timeline conversion
	// through ClientTime is real, as it is between two machines.
	hostClock := clock.Func(func() int64 { return clk.Now() + int64(3*time.Second) })
	clientClock := clock.Func(clk.Now)

	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  2 * time.Second,
		SampleRate: 48000,
		Channels:   2,
		Source:     host.NewSilenceSource(),
		Clock:      hostClock,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)

	dial := func(name string) *client.Client {
		c, err := client.Dial(context.Background(), client.Config{Addr: srv.Addr(), Name: name, Clock: clientClock})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		waitFor(t, 3*time.Second, name+" sync", func() bool {
			s := c.Snapshot()
			return s.Synced && s.Samples >= 4
		})
		return c
	}
	player := func(c *client.Client) *nativeplayer.Player {
		p, err := nativeplayer.New(c)
		if err != nil {
			t.Skipf("native player unavailable: %v", err)
		}
		t.Cleanup(p.Close)
		p.SetVolume(0)
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	first := dial("first")
	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	p1 := player(first)

	// Let the session pass its epoch so the second client is a true late
	// join: its first frames are seconds into the timeline.
	time.Sleep(3 * time.Second)
	second := dial("second")
	waitFor(t, 3*time.Second, "second audio", func() bool {
		s := second.Snapshot()
		return s.Started && s.Chunks > 0
	})
	p2 := player(second)

	time.Sleep(3 * time.Second)
	s1, s2 := p1.Stats(), p2.Stats()
	if s1.RenderFrame <= 0 || s2.RenderFrame <= 0 {
		t.Fatalf("render frames: first=%d second=%d", s1.RenderFrame, s2.RenderFrame)
	}
	if s2.BufferedFrames <= 0 {
		t.Fatalf("late joiner has no buffered frames: %+v", s2)
	}
	if s2.Underruns > 5 {
		t.Fatalf("late joiner underran: %+v", s2)
	}
	if diff := s1.RenderFrame - s2.RenderFrame; diff < -4800 || diff > 4800 {
		t.Fatalf("players are not aligned: first=%d second=%d", s1.RenderFrame, s2.RenderFrame)
	}
}
