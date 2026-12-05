package nativeplayer_test

import (
	"context"
	"os"
	"testing"
	"time"

	"uniform/internal/client"
	"uniform/internal/clock"
	"uniform/internal/engine"
	"uniform/internal/host"
	"uniform/internal/nativeplayer"
)

// TestSystemAudioPipeline captures the Mac's own output, sends it through
// the real TCP host and plays it with the native player. It is skipped
// unless UNIFORM_AUDIO_TEST is set and something is playing on the Mac,
// because a process tap only produces frames while audio flows.
func TestSystemAudioPipeline(t *testing.T) {
	if os.Getenv("UNIFORM_AUDIO_TEST") == "" {
		t.Skip("set UNIFORM_AUDIO_TEST=1 and play audio to capture system output")
	}
	ec, err := engine.NewClock()
	if err != nil {
		if engine.Unavailable(err) {
			t.Skip("native engine not built")
		}
		t.Fatal(err)
	}
	clk := clock.Func(ec.Now)

	capturer, err := engine.NewCapturer()
	if err != nil {
		t.Fatal(err)
	}
	source := host.NewCaptureSource(capturer)
	t.Cleanup(func() { _ = source.Close() })

	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  800 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Source:     source,
		Clock:      clk,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)

	cli, err := client.Dial(context.Background(), client.Config{
		Addr:  srv.Addr(),
		Name:  "capture-test",
		Clock: clk,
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
	waitFor(t, 3*time.Second, "captured audio", func() bool {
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
	// The prebuffer is 800 ms; stay through the epoch so playback starts.
	time.Sleep(1200 * time.Millisecond)

	st := p.Stats()
	if st.RenderFrame <= 0 {
		t.Fatalf("render callback did not consume frames: %+v", st)
	}
	if st.BufferedFrames <= 0 {
		t.Fatalf("native ring is empty: %+v", st)
	}
	if st.Underruns > 5 {
		t.Fatalf("too many native underruns: %+v", st)
	}
	t.Logf("native player: %+v", st)
}
