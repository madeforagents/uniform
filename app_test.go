package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"uniform/internal/client"
	"uniform/internal/engine"
	"uniform/internal/host"
)

func TestViewRendersOneMode(t *testing.T) {
	a := newApp()
	a.mode = modeListen
	tt := ui.NewTester(a.view, 960, 640)
	for _, want := range []string{"Uniform", "Listen", "Connect", "Start listening"} {
		if !tt.HasText(want) {
			t.Errorf("view lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Play on this device") {
		t.Errorf("client panel is shown in listen mode: %q", tt.Texts())
	}

	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{"Connect to host", "Play on this device", "Monitor volume"} {
		if !tt.HasText(want) {
			t.Errorf("connect mode lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Start listening") {
		t.Errorf("host panel is shown in connect mode: %q", tt.Texts())
	}

	if err := tt.Click("Listen"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start listening") || tt.HasText("Play on this device") {
		t.Errorf("switching back to listen mode failed: %q", tt.Texts())
	}
}

func TestViewSpeaksChinese(t *testing.T) {
	a := newApp()
	a.mode = modeListen
	tt := ui.NewTester(a.view, 960, 640)
	if !tt.HasText("Start listening") {
		t.Fatalf("English view lacks its button: %q", tt.Texts())
	}

	tt.SetLocale("zh-Hans")
	for _, want := range []string{"同步音频实验室", "监听", "连接", "开始监听"} {
		if !tt.HasText(want) {
			t.Errorf("Chinese view lacks %q; texts: %q", want, tt.Texts())
		}
	}

	tt.SetLocale("en")
	if !tt.HasText("Start listening") {
		t.Errorf("switching back to English failed: %q", tt.Texts())
	}
}

func TestStartAndStopHostFromView(t *testing.T) {
	a := newApp()
	a.mode = modeListen
	a.hostAddr = "127.0.0.1:0"
	a.monitorOn = false
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start listening"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Stop listening") {
		t.Fatalf("host did not start; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started := a.srv != nil
	a.mu.Unlock()
	if !started {
		t.Fatal("server is nil after Start listening")
	}

	if err := tt.Click("Stop listening"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start listening") {
		t.Fatalf("host did not stop; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started = a.srv != nil
	a.mu.Unlock()
	if started {
		t.Fatal("server is not nil after Stop listening")
	}
}

func TestAppPlaysThroughNativePlayer(t *testing.T) {
	if _, err := engine.NewClock(); err != nil && engine.Unavailable(err) {
		t.Skip("native engine not built")
	}
	a := newApp()
	a.mode = modeConnect
	a.volume = 0 // keep the automated test silent
	t.Cleanup(a.close)

	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  600 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Source:     host.NewToneSource(48000, 2, 440),
		Clock:      a.clk,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	a.clientAddr = srv.Addr()

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Connect to host"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "client sync", func() bool {
		s := a.snapshot()
		return s.clientActive && s.client.Synced && s.client.Samples >= 4
	})
	if err := srv.StartSession(); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "native player", func() bool {
		a.mu.Lock()
		native := a.nativeOut != nil
		a.mu.Unlock()
		return native
	})

	// The host prebuffers 600 ms before the first frame plays.
	time.Sleep(1200 * time.Millisecond)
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
	a.mode = modeListen
	a.hostAddr = "127.0.0.1:0"
	a.captureOn = true
	a.volume = 0
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start listening"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv == nil {
		t.Fatal("host did not start")
	}

	cli, err := client.Dial(context.Background(), client.Config{
		Addr:  srv.Addr(),
		Name:  "capture-test",
		Clock: a.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cli.Close)
	waitApp(t, 5*time.Second, "client sync", func() bool {
		s := cli.Snapshot()
		return s.Synced && s.Samples >= 4
	})

	tt.Frame()
	if err := tt.Click("Start session"); err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "captured audio", func() bool {
		s := a.snapshot()
		return s.host.Started && s.captureActive && cli.Snapshot().BufferedFrames > 0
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
