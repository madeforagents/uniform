package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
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
	if runtime.GOOS == "ios" || runtime.GOOS == "android" {
		// A phone is not the host: leave this for the Mac's LAN address.
		clientAddr = ""
	}
	a := &App{
		hostAddr:   ":47832",
		clientAddr: clientAddr,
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

	ui.Scroll(c).Fill().Padding(20).Gap(14).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "Uniform").FontSize(26).Bold()
			ui.Text(c, "synchronized audio lab").FontSize(13).TextColor(t.TextMuted)
		})
		ui.Text(c, "Real TCP, NTP-style clock sync and a jitter buffer. On Apple platforms playback runs through AVAudioSourceNode on the host clock; elsewhere MyGo's development monitor is used.").
			FontSize(12).TextColor(t.TextMuted)

		if s.stacked {
			ui.Column(c).FillWidth().Gap(14).Children(func() {
				a.hostCard(c, s)
				a.clientCard(c, s)
			})
		} else {
			ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Stretch).Children(func() {
				a.hostCard(c, s)
				a.clientCard(c, s)
			})
		}

		ui.Text(c, "For another device: set the client address to the host's LAN IP :47832, and allow incoming connections and local network access when the system asks.").
			FontSize(12).TextColor(t.TextMuted)
	})
}

func (a *App) hostCard(c *ui.Context, s viewState) {
	t := c.Theme()
	card(c, "Host", !s.stacked, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("host-addr"), &a.hostAddr).Placeholder(":47832").Grow(1)
			if s.hostRunning {
				if ui.Button(c.Key("host-stop"), "Stop host").Clicked() {
					a.stopHost()
				}
			} else if ui.PrimaryButton(c.Key("host-start"), "Start host").Clicked() {
				a.startHost()
			}
		})

		if runtime.GOOS == "darwin" {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				on := s.captureOn
				if ui.Switch(c.Key("capture-system"), &on).Changed() && !s.host.Started {
					a.setCaptureOn(on)
				}
				ui.Text(c, "Capture system audio").FontSize(12)
				if !s.captureAvailable {
					ui.Text(c, "· native module not built").FontSize(11).TextColor(t.TextMuted)
				}
			})
			if s.captureOn && s.captureAvailable {
				ui.Text(c, "System output is muted on this Mac while a session runs.").FontSize(11).TextColor(t.TextMuted)
			}
		}
		stat(c, "State", hostState(s))
		stat(c, "Address", s.host.Addr)
		stat(c, "Source", sourceState(s))
		stat(c, "Clients", fmt.Sprintf("%d", len(s.host.Clients)))
		for _, p := range s.host.Clients {
			ui.Textf(c, "• %s  %s  %d pings", p.Name, p.Remote, p.Pings).FontSize(12)
		}
		if len(s.host.Clients) == 0 {
			ui.Text(c, "Connect a client before starting a session.").FontSize(12).TextColor(t.TextMuted)
		}

		ui.Divider(c)
		ui.Row(c).Gap(8).Children(func() {
			start := ui.PrimaryButton(c.Key("session-start"), "Start session").
				Disabled(!s.hostRunning || len(s.host.Clients) == 0 || s.host.Started)
			if start.Clicked() {
				a.startSession()
			}
			stop := ui.Button(c.Key("session-stop"), "Stop session").Disabled(!s.host.Started)
			if stop.Clicked() {
				a.stopSession()
			}
		})

		if s.host.Started {
			until := time.Duration(s.host.StartAtNS - s.host.NowNS)
			if until < 0 {
				until = 0
			}
			stat(c, "Timeline", fmt.Sprintf("frame %d · starts in %s", s.host.NextFrame, until.Round(time.Millisecond)))
		}
		if s.host.LastError != "" {
			ui.Text(c, s.host.LastError).FontSize(12).TextColor(t.Danger)
		}
		if s.hostErr != "" {
			ui.Text(c, s.hostErr).FontSize(12).TextColor(t.Danger)
		}
	})
}

func (a *App) clientCard(c *ui.Context, s viewState) {
	t := c.Theme()
	card(c, "Client", !s.stacked, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("client-addr"), &a.clientAddr).Placeholder("host LAN IP:47832").Grow(1)
			switch {
			case s.clientActive:
				if ui.Button(c.Key("client-stop"), "Disconnect").Clicked() {
					a.disconnectClient()
				}
			case s.connecting:
				ui.Button(c.Key("client-connecting"), "Connecting…").Disabled(true)
			default:
				if ui.PrimaryButton(c.Key("client-start"), "Connect").Clicked() {
					a.connectClient()
				}
			}
		})

		state := "disconnected"
		if s.connecting {
			state = "connecting"
		} else if s.clientConnected {
			state = "connected"
		} else if s.clientActive {
			state = "connection lost"
		}
		stat(c, "State", state)
		if s.client.Synced {
			stat(c, "Clock offset", fmt.Sprintf("%+.3f ms", s.client.OffsetMS))
			stat(c, "Clock RTT", fmt.Sprintf("%.3f ms", s.client.RTTMS))
		} else {
			stat(c, "Clock", "syncing…")
		}
		if s.client.Started {
			stat(c, "Timeline", "playing")
			stat(c, "Buffer", fmt.Sprintf("%.1f ms (%d frames)", s.client.BufferedMS, s.client.BufferedFrames))
			stat(c, "Underruns", fmt.Sprintf("%d", s.client.Underruns))
			stat(c, "Chunks", fmt.Sprintf("%d · %.1f KB", s.client.Chunks, float64(s.client.Bytes)/1024))
			if s.client.LastChunkAgeMS > 0 {
				stat(c, "Last chunk", fmt.Sprintf("%.1f ms ago", s.client.LastChunkAgeMS))
			}
		}

		ui.Divider(c)
		stat(c, "Output", outState(s))
		if s.nativeOut && s.client.Started {
			stat(c, "Output buffer", fmt.Sprintf("%.1f ms", float64(s.playerStats.BufferedFrames)*1000/48000))
			stat(c, "Output underruns", fmt.Sprintf("%d", s.playerStats.Underruns))
			if s.playerStats.OutputName != "" {
				route := s.playerStats.OutputName
				if s.playerStats.OutputType != "" {
					route += " · " + s.playerStats.OutputType
				}
				stat(c, "Route", route)
				if s.playerStats.OutputLatencyMS > 0 {
					stat(c, "Output latency", fmt.Sprintf("%.1f ms", s.playerStats.OutputLatencyMS))
				}
				if s.playerStats.Bluetooth {
					ui.Text(c, "Bluetooth output adds latency that the other devices cannot compensate for; use a wired or built-in output to judge sync.").
						FontSize(11).TextColor(t.Warning)
				}
			}
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			on := s.monitorOn
			if ui.Switch(c.Key("monitor"), &on).Changed() {
				a.setMonitorOn(on)
			}
			ui.Text(c, "Play on this PC").FontSize(12)
		})
		vol := s.volume
		if ui.Slider(c.Key("volume"), &vol, 0, 1).Label("Monitor volume").Changed() {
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

func card(c *ui.Context, title string, grow bool, body func()) {
	t := c.Theme()
	column := ui.Column(c).Padding(16).Gap(10).Radius(12).
		Background(t.Surface).Border(1, t.Border)
	if grow {
		column.Grow(1).Basis(0)
	} else {
		column.FillWidth()
	}
	column.Children(func() {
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

func hostState(s viewState) string {
	switch {
	case s.host.Started:
		return "session running"
	case s.hostRunning:
		return "listening"
	default:
		return "stopped"
	}
}

func outState(s viewState) string {
	if s.outKind == "" {
		return "not open"
	}
	return s.outKind
}

func sourceState(s viewState) string {
	if s.host.Started && s.captureActive {
		return "system audio (muted locally)"
	}
	if s.host.Started {
		return "440 Hz test tone"
	}
	if s.captureOn {
		return "system audio on next session"
	}
	return "440 Hz test tone"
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
				a.outKind = "native · AVAudioSourceNode"
			} else {
				np.Close()
			}
		}
		if out == nil {
			out = monitor.New(cli)
			a.outKind = "mygo · development monitor"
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
	connecting       bool
	stacked          bool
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
	win := a.win
	a.mu.Unlock()

	if win != nil {
		width, _ := win.Size()
		st.stacked = width < 760
	}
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
