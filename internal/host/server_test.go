package host_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"uniform/internal/client"
	"uniform/internal/host"
)

func waitFor(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newServer(t *testing.T) *host.Server {
	t.Helper()
	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  300 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Source:     host.NewToneSource(48000, 2, 440),
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

func TestStartSessionWithoutClients(t *testing.T) {
	srv := newServer(t)
	err := srv.StartSession()
	if !errors.Is(err, host.ErrNoClients) {
		t.Fatalf("err = %v, want ErrNoClients", err)
	}
}

func TestSetSourceOnlyBetweenSessions(t *testing.T) {
	srv := newServer(t)
	c, err := client.Dial(context.Background(), client.Config{Addr: srv.Addr(), Name: "source"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	waitFor(t, 3*time.Second, "sync", func() bool { return c.Snapshot().Synced })

	if err := srv.SetSource(host.NewToneSource(48000, 2, 880)); err != nil {
		t.Fatal(err)
	}
	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetSource(host.NewToneSource(48000, 2, 440)); err == nil {
		t.Fatal("SetSource succeeded during a session")
	}
	srv.StopSession()
	if err := srv.SetSource(host.NewToneSource(48000, 2, 440)); err != nil {
		t.Fatalf("SetSource after the session: %v", err)
	}
}

func TestLoopback(t *testing.T) {
	srv := newServer(t)
	c, err := client.Dial(context.Background(), client.Config{
		Addr: srv.Addr(),
		Name: "loopback",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	waitFor(t, 3*time.Second, "a clock estimate", func() bool {
		return c.Snapshot().Synced
	})

	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "audio chunks", func() bool {
		s := c.Snapshot()
		return s.Started && s.Chunks > 0 && s.BufferedFrames > 0
	})

	snap := c.Snapshot()
	if !snap.Timeline.Valid() {
		t.Fatalf("timeline = %+v", snap.Timeline)
	}
	if snap.Timeline.EpochNS < time.Now().UnixNano() {
		t.Fatalf("session epoch is in the past")
	}

	dst := make([]int16, 960*2)
	waitFor(t, 2*time.Second, "the first audio block", func() bool {
		return c.ReadAt(0, dst) == 960
	})

	hostSnap := srv.Snapshot()
	if len(hostSnap.Clients) != 1 || hostSnap.Clients[0].Name != "loopback" {
		t.Fatalf("clients = %+v", hostSnap.Clients)
	}
	if !hostSnap.Started || hostSnap.NextFrame == 0 {
		t.Fatalf("host snapshot = %+v", hostSnap)
	}

	srv.StopSession()
	waitFor(t, 2*time.Second, "stop", func() bool {
		return !c.Snapshot().Started
	})
}
