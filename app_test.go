package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"uniform/internal/engine"
)

func TestViewRenders(t *testing.T) {
	a := newApp()
	a.monitorOn = false
	tt := ui.NewTester(a.view, 960, 640)
	for _, want := range []string{"Uniform", "Start host", "Connect", "Play on this PC"} {
		if !tt.HasText(want) {
			t.Errorf("view lacks %q; texts: %q", want, tt.Texts())
		}
	}
}

func TestStartAndStopHostFromView(t *testing.T) {
	a := newApp()
	a.hostAddr = "127.0.0.1:0"
	a.monitorOn = false
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Stop host") {
		t.Fatalf("host did not start; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started := a.srv != nil
	a.mu.Unlock()
	if !started {
		t.Fatal("server is nil after Start host")
	}

	if err := tt.Click("Stop host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start host") {
		t.Fatalf("host did not stop; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started = a.srv != nil
	a.mu.Unlock()
	if started {
		t.Fatal("server is not nil after Stop host")
	}
}

func TestAppPlaysThroughNativePlayer(t *testing.T) {
	if _, err := engine.NewClock(); err != nil && engine.Unavailable(err) {
		t.Skip("native engine not built")
	}
	a := newApp()
	a.hostAddr = "127.0.0.1:0"
	a.volume = 0 // keep the automated test silent
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	a.mu.Lock()
	if a.srv == nil {
		a.mu.Unlock()
		t.Fatal("host did not start")
	}
	a.clientAddr = a.srv.Addr()
	a.mu.Unlock()
	tt.Frame()
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}

	waitApp(t, 5*time.Second, "client sync", func() bool {
		s := a.snapshot()
		return s.clientActive && s.client.Synced && s.client.Samples >= 4
	})
	tt.Frame()
	if err := tt.Click("Start session"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "native player", func() bool {
		a.mu.Lock()
		native := a.nativeOut != nil
		kind := a.outKind
		a.mu.Unlock()
		return native && strings.Contains(kind, "native")
	})

	// The host prebuffers two seconds before the first frame plays.
	time.Sleep(2500 * time.Millisecond)
	a.mu.Lock()
	native := a.nativeOut
	a.mu.Unlock()
	if native == nil {
		t.Fatal("native player is gone")
	}
	if st := native.Stats(); st.RenderFrame <= 0 {
		t.Fatalf("native player did not render: %+v", st)
	}
}

func TestAppCapturesSystemAudio(t *testing.T) {
	if os.Getenv("UNIFORM_AUDIO_TEST") == "" {
		t.Skip("set UNIFORM_AUDIO_TEST=1 and play audio to capture system output")
	}
	a := newApp()
	if !a.captureAvailable {
		t.Skip("native capture module not built")
	}
	a.hostAddr = "127.0.0.1:0"
	a.captureOn = true
	a.volume = 0
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	a.mu.Lock()
	a.clientAddr = a.srv.Addr()
	a.mu.Unlock()
	tt.Frame()
	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "client sync", func() bool {
		s := a.snapshot()
		return s.clientActive && s.client.Synced && s.client.Samples >= 4
	})
	tt.Frame()
	if err := tt.Click("Start session"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "captured audio", func() bool {
		s := a.snapshot()
		return s.host.Started && s.captureActive && s.client.BufferedFrames > 0
	})

	tt.Frame()
	if err := tt.Click("Stop session"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 3*time.Second, "capture stop", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.captureSrc == nil
	})
}

func waitApp(t *testing.T, timeout time.Duration, what string, fn func() bool) {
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
