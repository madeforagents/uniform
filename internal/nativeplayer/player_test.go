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

func TestPlaybackPipeline(t *testing.T) {
	c, err := engine.NewClock()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	// Pretend the host booted three seconds before this client, so the
	// host↔client clock conversion in the player is real. The player reads
	// the machine's raw clock, which is the client clock.
	const bootSkew = int64(3 * time.Second)
	hostClock := clock.Func(func() int64 { return c.Now() + bootSkew })
	clientClock := clock.Func(c.Now)

	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  600 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Clock:      hostClock,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)

	cli, err := client.Dial(context.Background(), client.Config{
		Addr:  srv.Addr(),
		Name:  "native-player-test",
		Clock: clientClock,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cli.Close)

	waitFor(t, 3*time.Second, "sync", func() bool {
		s := cli.Snapshot()
		return s.Synced && s.Samples >= 4
	})
	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "audio", func() bool {
		s := cli.Snapshot()
		return s.Started && s.BufferedFrames > 0
	})

	p, err := nativeplayer.New(cli)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	p.SetVolume(0.05)
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	// The session epoch is 600 ms after Start; stay through it so the
	// render callback actually consumes frames.
	time.Sleep(900 * time.Millisecond)

	st := p.Stats()
	if !st.Playing {
		t.Fatal("native player is not playing")
	}
	if st.RenderFrame <= 0 {
		t.Fatalf("render callback did not consume frames: %+v", st)
	}
	if st.BufferedFrames <= 0 {
		t.Fatalf("native ring is empty: %+v", st)
	}
	if st.Underruns > 2 {
		t.Fatalf("too many underruns: %+v", st)
	}
}

func waitFor(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
