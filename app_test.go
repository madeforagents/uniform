package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"uniform/internal/client"
	"uniform/internal/discovery"
	"uniform/internal/engine"
	"uniform/internal/host"
)

func TestViewRendersOneMode(t *testing.T) {
	a := newTestApp()
	a.mode = modeListen
	tt := ui.NewTester(a.view, 960, 640)
	for _, want := range []string{"Uniform", "Settings", "Listen", "Connect", "Start listening", "Details"} {
		if !tt.HasText(want) {
			t.Errorf("view lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Choose a nearby host") {
		t.Errorf("client panel is shown in listen mode: %q", tt.Texts())
	}

	if err := tt.Click("Connect"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{"Choose a nearby host", "Enter address manually"} {
		if !tt.HasText(want) {
			t.Errorf("connect mode lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Start listening") || tt.HasText("Details") {
		t.Errorf("listen panel is shown in connect mode: %q", tt.Texts())
	}

	if err := tt.Click("Listen"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start listening") || tt.HasText("Choose a nearby host") {
		t.Errorf("switching back to listen mode failed: %q", tt.Texts())
	}
}

func TestViewSpeaksChinese(t *testing.T) {
	a := newTestApp()
	a.mode = modeListen
	tt := ui.NewTester(a.view, 960, 640)
	if !tt.HasText("Start listening") {
		t.Fatalf("English view lacks its button: %q", tt.Texts())
	}

	tt.SetLocale("zh-Hans")
	for _, want := range []string{"设置", "监听", "连接", "开始监听", "详情"} {
		if !tt.HasText(want) {
			t.Errorf("Chinese view lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{"选择附近的主机", "手动输入地址"} {
		if !tt.HasText(want) {
			t.Errorf("Chinese connect mode lacks %q; texts: %q", want, tt.Texts())
		}
	}

	tt.SetLocale("en")
	if !tt.HasText("Choose a nearby host") {
		t.Errorf("switching back to English failed: %q", tt.Texts())
	}
}

func TestSettingsMenu(t *testing.T) {
	a := newTestApp()
	a.mode = modeListen
	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	menu := tt.Menu()
	for _, want := range []string{"Language", "Play on this device"} {
		found := false
		for _, item := range menu {
			if item == want {
				found = true
			}
		}
		if !found {
			t.Errorf("settings menu lacks %q: %q", want, menu)
		}
	}
	if err := tt.ChooseMenuItem("Language", "简体中文"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	choice := a.localeChoice
	a.mu.Unlock()
	if choice != "zh-Hans" {
		t.Fatalf("chosen locale = %q, want zh-Hans", choice)
	}
}

func TestStartAndStopHostFromView(t *testing.T) {
	a := newTestApp()
	if !a.captureAvailable {
		t.Skip("native capture module not built")
	}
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
	a := newTestApp()
	a.mode = modeConnect
	a.volume = 0 // keep the automated test silent
	t.Cleanup(a.close)

	srv := host.New(host.Config{
		Addr:       "127.0.0.1:0",
		Chunk:      20 * time.Millisecond,
		Prebuffer:  600 * time.Millisecond,
		SampleRate: 48000,
		Channels:   2,
		Source:     host.NewSilenceSource(),
		Clock:      a.clk,
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	a.clientAddr = srv.Addr()

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Enter address manually"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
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
	a := newTestApp()
	if !a.captureAvailable {
		t.Skip("native capture module not built")
	}
	a.mode = modeListen
	a.hostAddr = "127.0.0.1:0"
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

	// A client connecting starts the session automatically.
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

func TestAutoSessionOnClientConnect(t *testing.T) {
	a := newTestApp()
	if !a.captureAvailable {
		t.Skip("native capture module not built")
	}
	a.mode = modeListen
	a.hostAddr = "127.0.0.1:0"
	a.volume = 0
	t.Cleanup(a.close)
	a.startHost()
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv == nil {
		t.Fatal("host did not start")
	}

	cli, err := client.Dial(context.Background(), client.Config{
		Addr:  srv.Addr(),
		Name:  "auto-session-test",
		Clock: a.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitApp(t, 5*time.Second, "automatic session", func() bool {
		return srv.Snapshot().Started && cli.Snapshot().Started
	})

	cli.Close()
	waitApp(t, 5*time.Second, "automatic stop", func() bool {
		s := srv.Snapshot()
		return !s.Started && len(s.Clients) == 0
	})
}

func TestViewListsNearbyHosts(t *testing.T) {
	a := newTestApp()
	a.mode = modeConnect
	a.browser = &fakeBrowser{services: []discovery.Service{
		{Name: "Uniform · Studio", HostName: "studio.local.", Addresses: []string{"192.168.1.2"}, Port: 47832},
		{Name: "Still resolving", Port: 47832},
	}}
	tt := ui.NewTester(a.view, 960, 640)
	for _, want := range []string{"Nearby hosts", "Uniform · Studio", "192.168.1.2:47832"} {
		if !tt.HasText(want) {
			t.Errorf("view lacks %q; texts: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Still resolving") {
		t.Errorf("unresolved host is shown: %q", tt.Texts())
	}
}

func TestUsableHosts(t *testing.T) {
	hosts := usableHosts([]discovery.Service{
		{Name: "new", Addresses: []string{"192.168.1.2"}, Port: 47832, TXT: map[string]string{"v": "1"}},
		{Name: "old", Addresses: []string{"192.168.1.3"}, Port: 47832, TXT: map[string]string{"v": "2"}},
		{Name: "duplicate", Addresses: []string{"192.168.1.2"}, Port: 47832},
		{Name: "pending", Port: 47832},
	})
	if len(hosts) != 1 || hosts[0].Name != "new" {
		t.Fatalf("usableHosts() = %+v, want only new", hosts)
	}
}

func newTestApp() *App {
	a := newApp()
	a.discoveryOff = true
	return a
}

type fakeBrowser struct {
	services []discovery.Service
}

func (f *fakeBrowser) Start() error                  { return nil }
func (f *fakeBrowser) Close() error                  { return nil }
func (f *fakeBrowser) Err() string                   { return "" }
func (f *fakeBrowser) Services() []discovery.Service { return f.services }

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
