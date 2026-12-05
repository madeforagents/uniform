package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"uniform/internal/client"
	"uniform/internal/clock"
	"uniform/internal/engine"
	"uniform/internal/host"
	"uniform/internal/monitor"
	"uniform/internal/nativeplayer"
	"uniform/locales"
)

const (
	modeListen = iota
	modeConnect
)

// audioOutput is what the client can play through: the native
// sample-accurate player, or MyGo's development monitor as a fallback.
type audioOutput interface {
	Start() error
	Pause()
	SetVolume(float64)
	Close()
}

// App is the window's state. The server and client do the work; App only
// wires them to the interface.
type App struct {
	win *mygo.Window

	mu         sync.Mutex
	srv        *host.Server
	cli        *client.Client
	clk        clock.Clock
	out        audioOutput
	nativeOut  *nativeplayer.Player
	outKind    string
	captureSrc *host.CaptureSource

	mode         int
	localeChoice string

	hostAddr         string
	clientAddr       string
	hostErr          string
	clientErr        string
	connecting       bool
	monitorOn        bool
	captureOn        bool
	captureAvailable bool
	volume           float64
}

func newApp() *App {
	clk := clock.Mono()
	if c, err := engine.NewClock(); err == nil {
		clk = clock.Func(c.Now)
	}
	clientAddr := "127.0.0.1:47832"
	mode := modeListen
	if runtime.GOOS == "ios" || runtime.GOOS == "android" {
		// A phone is not the host: leave this for the Mac's LAN address.
		clientAddr = ""
		mode = modeConnect
	}
	a := &App{
		hostAddr:   ":47832",
		clientAddr: clientAddr,
		mode:       mode,
		clk:        clk,
		monitorOn:  true,
		volume:     0.15,
	}
	if c, err := engine.NewCapturer(); err == nil {
		a.captureAvailable = true
		_ = c.Close()
	}
	return a
}

func (a *App) view(c *ui.Context) {
	t := c.Theme()
	s := a.snapshot()
	l := locales.In(c.Locale())

	ui.Scroll(c).Fill().Padding(20).Gap(14).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "Uniform").FontSize(26).Bold()
			ui.Text(c, l.AppSubtitle()).FontSize(13).TextColor(t.TextMuted)
			ui.Spacer(c)
			a.languageMenu(c, l, c.Locale())
		})
		ui.Text(c, l.AppIntro()).FontSize(12).TextColor(t.TextMuted)

		mode := s.mode
		if ui.Segmented(c.Key("mode"), &mode, l.Listen(), l.Connect()).FillEqually().Changed() {
			a.setMode(mode)
		}
		if s.mode == modeListen {
			a.hostCard(c, s, l)
		} else {
			a.clientCard(c, s, l)
		}

		ui.Text(c, l.Footer()).FontSize(12).TextColor(t.TextMuted)
	})
}

func (a *App) languageMenu(c *ui.Context, l locales.Messages, locale string) {
	label := "English"
	if strings.HasPrefix(locale, "zh") {
		label = "简体中文"
	}
	ui.MenuButton(c, label, func(m *ui.Menu) {
		a.mu.Lock()
		chosen := a.localeChoice
		a.mu.Unlock()
		if m.Item(l.FollowSystem()).Radio(chosen == "").Chosen() {
			a.setLocale("")
		}
		if m.Item("English").Radio(chosen == "en").Chosen() {
			a.setLocale("en")
		}
		if m.Item("简体中文").Radio(strings.HasPrefix(chosen, "zh")).Chosen() {
			a.setLocale("zh-Hans")
		}
	}).Label(l.Language())
}

func (a *App) hostCard(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	card(c, l.HostTitle(), func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("host-addr"), &a.hostAddr).Placeholder(l.HostAddrPlaceholder()).Grow(1)
			if s.hostRunning {
				if ui.Button(c.Key("host-stop"), l.StopHost()).Clicked() {
					a.stopHost()
				}
			} else if ui.PrimaryButton(c.Key("host-start"), l.StartHost()).Clicked() {
				a.startHost()
			}
		})

		if runtime.GOOS == "darwin" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				on := s.captureOn
				if ui.Switch(c.Key("capture-system"), &on).Changed() && !s.host.Started {
					a.setCaptureOn(on)
				}
				ui.Text(c, l.CaptureSystemAudio()).FontSize(12)
				if !s.captureAvailable {
					ui.Text(c, "· "+l.NativeModuleMissing()).FontSize(11).TextColor(t.TextMuted)
				}
			})
			if s.captureOn && s.captureAvailable {
				ui.Text(c, l.SystemAudioMuted()).FontSize(11).TextColor(t.TextMuted)
			}
		}
		stat(c, l.State(), hostState(s, l))
		stat(c, l.Address(), s.host.Addr)
		stat(c, l.Source(), sourceState(s, l))
		stat(c, l.Clients(), fmt.Sprintf("%d", len(s.host.Clients)))
		for _, p := range s.host.Clients {
			ui.Text(c, l.PeerLine(p.Name, p.Remote, fmt.Sprintf("%d", p.Pings))).FontSize(12)
		}
		if len(s.host.Clients) == 0 {
			ui.Text(c, l.ConnectFirst()).FontSize(12).TextColor(t.TextMuted)
		}

		ui.Divider(c)
		ui.Row(c).Gap(8).Children(func() {
			start := ui.PrimaryButton(c.Key("session-start"), l.StartSession()).
				Disabled(!s.hostRunning || len(s.host.Clients) == 0 || s.host.Started)
			if start.Clicked() {
				a.startSession()
			}
			stop := ui.Button(c.Key("session-stop"), l.StopSession()).Disabled(!s.host.Started)
			if stop.Clicked() {
				a.stopSession()
			}
		})

		if s.host.Started {
			until := time.Duration(s.host.StartAtNS - s.host.NowNS)
			if until < 0 {
				until = 0
			}
			stat(c, l.Timeline(), l.TimelineFrame(
				fmt.Sprintf("%d", s.host.NextFrame),
				until.Round(time.Millisecond).String(),
			))
		}
		if s.host.LastError != "" {
			ui.Text(c, s.host.LastError).FontSize(12).TextColor(t.Danger)
		}
		if s.hostErr != "" {
			ui.Text(c, s.hostErr).FontSize(12).TextColor(t.Danger)
		}
	})
}

func (a *App) clientCard(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	card(c, l.ClientTitle(), func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("client-addr"), &a.clientAddr).Placeholder(l.ClientAddrPlaceholder()).Grow(1)
			switch {
			case s.clientActive:
				if ui.Button(c.Key("client-stop"), l.Disconnect()).Clicked() {
					a.disconnectClient()
				}
			case s.connecting:
				ui.Button(c.Key("client-connecting"), l.Connecting()).Disabled(true)
			default:
				if ui.PrimaryButton(c.Key("client-start"), l.ConnectHost()).Clicked() {
					a.connectClient()
				}
			}
		})

		state := l.StateDisconnected()
		if s.connecting {
			state = l.StateConnecting()
		} else if s.clientConnected {
			state = l.StateConnected()
		} else if s.clientActive {
			state = l.StateLost()
		}
		stat(c, l.State(), state)
		if s.client.Synced {
			stat(c, l.ClockOffset(), fmt.Sprintf("%+.3f ms", s.client.OffsetMS))
			stat(c, l.ClockRTT(), fmt.Sprintf("%.3f ms", s.client.RTTMS))
		} else {
			stat(c, l.Clock(), l.Syncing())
		}
		if s.client.Started {
			stat(c, l.Timeline(), l.Playing())
			stat(c, l.Buffer(), l.BufferValue(
				fmt.Sprintf("%.1f", s.client.BufferedMS),
				fmt.Sprintf("%d", s.client.BufferedFrames),
			))
			stat(c, l.Underruns(), fmt.Sprintf("%d", s.client.Underruns))
			stat(c, l.Chunks(), l.ChunksValue(
				fmt.Sprintf("%d", s.client.Chunks),
				fmt.Sprintf("%.1f", float64(s.client.Bytes)/1024),
			))
			if s.client.LastChunkAgeMS > 0 {
				stat(c, l.LastChunk(), l.LastChunkValue(fmt.Sprintf("%.1f", s.client.LastChunkAgeMS)))
			}
		}

		ui.Divider(c)
		stat(c, l.Output(), outState(s, l))
		if s.nativeOut && s.client.Started {
			stat(c, l.OutputBuffer(), fmt.Sprintf("%.1f ms", float64(s.playerStats.BufferedFrames)*1000/48000))
			stat(c, l.OutputUnderruns(), fmt.Sprintf("%d", s.playerStats.Underruns))
			if s.playerStats.OutputName != "" {
				route := s.playerStats.OutputName
				if s.playerStats.OutputType != "" {
					route += " · " + s.playerStats.OutputType
				}
				stat(c, l.Route(), route)
				if s.playerStats.OutputLatencyMS > 0 {
					stat(c, l.OutputLatency(), fmt.Sprintf("%.1f ms", s.playerStats.OutputLatencyMS))
				}
				if s.playerStats.Bluetooth {
					ui.Text(c, l.BluetoothWarning()).FontSize(11).TextColor(t.Warning)
				}
			}
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			on := s.monitorOn
			if ui.Switch(c.Key("monitor"), &on).Changed() {
				a.setMonitorOn(on)
			}
			ui.Text(c, l.PlayOnThisDevice()).FontSize(12)
		})
		vol := s.volume
		if ui.Slider(c.Key("volume"), &vol, 0, 1).Label(l.MonitorVolume()).Changed() {
			a.setVolume(vol)
		}

		if s.client.Err != "" {
			ui.Text(c, s.client.Err).FontSize(12).TextColor(t.Danger)
		}
		if s.clientErr != "" {
			ui.Text(c, s.clientErr).FontSize(12).TextColor(t.Danger)
		}
	})
}

func card(c *ui.Context, title string, body func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(16).Gap(10).Radius(12).
		Background(t.Surface).Border(1, t.Border).
		Children(func() {
			ui.Text(c, title).FontSize(16).Bold()
			body()
		})
}

func stat(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Width(86)
		ui.Text(c, value).FontSize(12).Grow(1)
	})
}

func hostState(s viewState, l locales.Messages) string {
	switch {
	case s.host.Started:
		return l.HostSessionRunning()
	case s.hostRunning:
		return l.HostListening()
	default:
		return l.HostStopped()
	}
}

func outState(s viewState, l locales.Messages) string {
	switch s.outKind {
	case "native":
		return l.OutputNative()
	case "development":
		return l.OutputDevelopment()
	default:
		return l.NotOpen()
	}
}

func sourceState(s viewState, l locales.Messages) string {
	if s.host.Started && s.captureActive {
		return l.SourceSystem()
	}
	if s.host.Started {
		return l.SourceTone()
	}
	if s.captureOn {
		return l.SourceSystemNext()
	}
	return l.SourceTone()
}

// --- actions ---------------------------------------------------------------

func (a *App) startHost() {
	a.mu.Lock()
	if a.srv != nil {
		a.mu.Unlock()
		return
	}
	addr := a.hostAddr
	a.mu.Unlock()

	// Capture starts with the session, not with the listener: a process tap
	// mutes the Mac's own output while it runs.
	srv := host.New(host.Config{
		Addr:       addr,
		Name:       "uniform-host",
		SampleRate: 48000,
		Channels:   2,
		Chunk:      20 * time.Millisecond,
		Prebuffer:  2 * time.Second,
		Source:     host.NewToneSource(48000, 2, 440),
		Clock:      a.clk,
	})
	if err := srv.Start(); err != nil {
		a.mu.Lock()
		a.hostErr = err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}

	a.mu.Lock()
	a.srv = srv
	a.hostErr = ""
	a.mu.Unlock()
	a.invalidate()
}

func (a *App) stopHost() {
	a.mu.Lock()
	srv := a.srv
	a.srv = nil
	capture := a.captureSrc
	a.captureSrc = nil
	cli := a.cli
	a.cli = nil
	out := a.out
	a.out = nil
	a.nativeOut = nil
	a.outKind = ""
	a.mu.Unlock()

	if capture != nil {
		go capture.Close()
	}
	if out != nil {
		go out.Close()
	}
	if cli != nil {
		go cli.Close()
	}
	if srv != nil {
		go srv.Stop()
	}
	a.invalidate()
}

func (a *App) startSession() {
	a.mu.Lock()
	srv := a.srv
	captureOn := a.captureOn && a.captureAvailable
	stale := a.captureSrc
	a.captureSrc = nil
	a.mu.Unlock()
	if stale != nil {
		go stale.Close()
	}
	if srv == nil {
		return
	}

	var capture *host.CaptureSource
	if captureOn {
		c, err := engine.NewCapturer()
		if err != nil {
			a.mu.Lock()
			a.hostErr = "system audio capture: " + err.Error()
			a.mu.Unlock()
		} else {
			capture = host.NewCaptureSource(c)
			if err := srv.SetSource(capture); err != nil {
				_ = capture.Close()
				capture = nil
			}
		}
	}

	if err := srv.StartSession(); err != nil {
		if capture != nil {
			_ = capture.Close()
			_ = srv.SetSource(host.NewToneSource(48000, 2, 440))
			capture = nil
		}
		a.mu.Lock()
		a.hostErr = err.Error()
		a.mu.Unlock()
	} else {
		a.mu.Lock()
		a.captureSrc = capture
		a.hostErr = ""
		a.mu.Unlock()
	}
	a.invalidate()
}

func (a *App) stopSession() {
	a.mu.Lock()
	srv := a.srv
	capture := a.captureSrc
	a.captureSrc = nil
	a.mu.Unlock()
	if srv != nil {
		srv.StopSession()
		_ = srv.SetSource(host.NewToneSource(48000, 2, 440))
	}
	if capture != nil {
		go capture.Close()
	}
	a.invalidate()
}

func (a *App) connectClient() {
	a.mu.Lock()
	if a.cli != nil || a.connecting {
		a.mu.Unlock()
		return
	}
	addr := a.clientAddr
	a.connecting = true
	a.clientErr = ""
	a.mu.Unlock()
	a.invalidate()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		name, _ := os.Hostname()
		if name == "" {
			name = "windows-dev"
		}
		cli, err := client.Dial(ctx, client.Config{Addr: addr, Name: name, Clock: a.clk})

		a.mu.Lock()
		a.connecting = false
		if err != nil {
			a.clientErr = err.Error()
			a.mu.Unlock()
			a.invalidate()
			return
		}
		a.cli = cli
		a.mu.Unlock()

		a.applyMonitor()
		a.invalidate()
	}()
}

func (a *App) disconnectClient() {
	a.mu.Lock()
	cli := a.cli
	out := a.out
	a.cli = nil
	a.out = nil
	a.nativeOut = nil
	a.outKind = ""
	a.mu.Unlock()

	if out != nil {
		go out.Close()
	}
	if cli != nil {
		go cli.Close()
	}
	a.invalidate()
}

func (a *App) applyMonitor() {
	a.mu.Lock()
	cli := a.cli
	out := a.out
	native := a.nativeOut
	on := a.monitorOn
	vol := a.volume
	if cli != nil && out == nil {
		if np, err := nativeplayer.New(cli); err == nil {
			// Start the engine even while muted: the render timeline must
			// keep moving with the session, or resuming would land on
			// frames that have already been dropped.
			if err := np.Start(); err == nil {
				native = np
				out = np
				a.nativeOut = np
				a.outKind = "native"
			} else {
				np.Close()
			}
		}
		if out == nil {
			out = monitor.New(cli)
			a.outKind = "development"
		}
		a.out = out
	}
	a.mu.Unlock()
	if out == nil {
		return
	}
	if native != nil {
		if on {
			// Start is idempotent; after a phone call interruption it is
			// what brings the engine back.
			_ = native.Start()
			native.SetVolume(vol)
		} else {
			native.SetVolume(0)
		}
		return
	}
	out.SetVolume(vol)
	if on {
		_ = out.Start()
	} else {
		out.Pause()
	}
}

func (a *App) setMonitorOn(on bool) {
	a.mu.Lock()
	a.monitorOn = on
	a.mu.Unlock()
	a.applyMonitor()
	a.invalidate()
}

func (a *App) setMode(mode int) {
	if mode != modeListen && mode != modeConnect {
		return
	}
	a.mu.Lock()
	old := a.mode
	if old == mode {
		a.mu.Unlock()
		return
	}
	a.mode = mode
	a.hostErr = ""
	a.clientErr = ""
	a.mu.Unlock()

	switch old {
	case modeListen:
		a.stopHost()
	case modeConnect:
		a.disconnectClient()
	}
	a.invalidate()
}

func (a *App) setLocale(tag string) {
	a.mu.Lock()
	a.localeChoice = tag
	a.mu.Unlock()
	mygo.App.SetLocale(tag)
	a.invalidate()
}

func (a *App) setCaptureOn(on bool) {
	a.mu.Lock()
	if a.srv != nil {
		if a.srv.Snapshot().Started {
			a.mu.Unlock()
			return
		}
	}
	a.captureOn = on
	a.mu.Unlock()
	a.invalidate()
}

func (a *App) setVolume(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	a.mu.Lock()
	a.volume = v
	out := a.out
	native := a.nativeOut
	on := a.monitorOn
	a.mu.Unlock()
	if out == nil {
		return
	}
	if native != nil && !on {
		out.SetVolume(0)
		return
	}
	out.SetVolume(v)
}

// --- snapshots -------------------------------------------------------------

type viewState struct {
	host             host.Snapshot
	client           client.Snapshot
	hostRunning      bool
	clientActive     bool
	clientConnected  bool
	mode             int
	connecting       bool
	monitorOn        bool
	captureOn        bool
	captureActive    bool
	captureAvailable bool
	volume           float64
	hostErr          string
	clientErr        string
	outKind          string
	nativeOut        bool
	playerStats      engine.PlayerStats
}

func (a *App) snapshot() viewState {
	a.mu.Lock()
	srv := a.srv
	cli := a.cli
	st := viewState{
		hostRunning:      srv != nil,
		clientActive:     cli != nil,
		mode:             a.mode,
		connecting:       a.connecting,
		monitorOn:        a.monitorOn,
		captureOn:        a.captureOn,
		captureActive:    a.captureSrc != nil,
		captureAvailable: a.captureAvailable,
		volume:           a.volume,
		hostErr:          a.hostErr,
		clientErr:        a.clientErr,
		outKind:          a.outKind,
		nativeOut:        a.nativeOut != nil,
	}
	native := a.nativeOut
	a.mu.Unlock()

	if srv != nil {
		st.host = srv.Snapshot()
		st.hostRunning = st.host.Running
	}
	if cli != nil {
		st.client = cli.Snapshot()
		st.clientConnected = st.client.Connected
	}
	if native != nil {
		st.playerStats = native.Stats()
	}
	return st
}

func (a *App) invalidate() {
	a.mu.Lock()
	win := a.win
	a.mu.Unlock()
	if win != nil {
		win.Invalidate()
	}
}

func (a *App) close() {
	a.mu.Lock()
	srv := a.srv
	cli := a.cli
	capture := a.captureSrc
	out := a.out
	a.srv = nil
	a.cli = nil
	a.captureSrc = nil
	a.out = nil
	a.nativeOut = nil
	a.outKind = ""
	a.mu.Unlock()

	if capture != nil {
		capture.Close()
	}
	if out != nil {
		out.Close()
	}
	if cli != nil {
		cli.Close()
	}
	if srv != nil {
		srv.Stop()
	}
}
