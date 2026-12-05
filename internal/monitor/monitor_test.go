package monitor_test

import (
	"context"
	"testing"
	"time"

	"uniform/internal/client"
	"uniform/internal/host"
	"uniform/internal/monitor"
)

type stepSource struct{}

func (stepSource) Read(dst []int16) error {
	for i := range dst {
		dst[i] = 1000
	}
	return nil
}

func (stepSource) Reset() {}

func TestReadFollowsTimeline(t *testing.T) {
	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  300 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Source:     stepSource{},
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)

	cli, err := client.Dial(context.Background(), client.Config{Addr: srv.Addr(), Name: "monitor"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cli.Close)

	waitFor(t, 3*time.Second, "sync", func() bool { return cli.Snapshot().Synced })
	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "audio", func() bool {
		s := cli.Snapshot()
		return s.Started && s.BufferedFrames > 0
	})

	snap := cli.Snapshot()
	waitFor(t, 3*time.Second, "the session epoch", func() bool {
		return time.Now().UnixNano() > snap.Timeline.EpochNS+50*int64(time.Millisecond)
	})

	m := monitor.New(cli)
	t.Cleanup(m.Close)
	buf := make([]float32, 480*2) // 10 ms
	if n, err := m.Read(buf); err != nil || n != len(buf) {
		t.Fatalf("Read = %d, %v", n, err)
	}
	nonZero := 0
	for _, v := range buf {
		if v != 0 {
			nonZero++
		}
	}
	if nonZero == 0 {
		t.Fatal("monitor returned only silence after the session epoch")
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
