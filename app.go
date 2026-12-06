package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"uniform/internal/client"
	"uniform/internal/clock"
	"uniform/internal/discovery"
	"uniform/internal/engine"
	"uniform/internal/host"
	"uniform/internal/live"
	"uniform/internal/monitor"
	"uniform/internal/nativeplayer"
	"uniform/internal/syscapture"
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

	mu             sync.Mutex
	sessionStartMu sync.Mutex
	srv            *host.Server
	cli            *client.Client
	clk            clock.Clock
	out            audioOutput
	nativeOut      *nativeplayer.Player
	liveOut        *live.Player
	outKind        string
	captureSrc     *host.CaptureSource

	liveSender  *live.Sender
	liveCapture engine.Capturer
	liveCancel  context.CancelFunc
	liveMode    bool

	hostOutMu sync.Mutex
	hostOut   engine.Player

	mode         int
	localeChoice string
	detailsOpen  bool
	showAddress  bool

	browser       discovery.Browser
	advertiser    discovery.Advertiser
	advertiseName string
	discoveryErr  string
	advertiseErr  string
	// discoveryOff keeps unit tests from opening Bonjour sockets.
	discoveryOff bool

	hostAddr         string
	clientAddr       string
	hostErr          string
	clientErr        string
	connecting       bool
	monitorOn        bool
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
	if c, err := syscapture.New(clk); err == nil {
		a.captureAvailable = true
		_ = c.Close()
	}
	return a
}

func (a *App) view(c *ui.Context) {
	s := a.snapshot()
	l := locales.In(c.Locale())

	ui.Scroll(c).Fill().Padding(20).Gap(16).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Uniform").FontSize(26).Bold()
			ui.Spacer(c)
			a.settingsMenu(c, s, l)
		})

		mode := s.mode
		if ui.Segmented(c.Key("mode"), &mode, l.Listen(), l.Connect()).FillEqually().Changed() {
			a.setMode(mode)
		}
		if s.mode == modeListen {
			a.hostPanel(c, s, l)
		} else {
			a.clientPanel(c, s, l)
		}
	})
}

func (a *App) settingsMenu(c *ui.Context, s viewState, l locales.Messages) {
	ui.MenuButton(c, l.Settings(), func(m *ui.Menu) {
		m.Submenu(l.Language(), func(sub *ui.Menu) {
			a.mu.Lock()
			chosen := a.localeChoice
			a.mu.Unlock()
			if sub.Item(l.FollowSystem()).Radio(chosen == "").Chosen() {
				a.setLocale("")
			}
			if sub.Item("English").Radio(chosen == "en").Chosen() {
				a.setLocale("en")
			}
			if sub.Item("简体中文").Radio(strings.HasPrefix(chosen, "zh")).Chosen() {
				a.setLocale("zh-Hans")
			}
		})

		m.Separator()
		on := s.monitorOn
		if m.Item(l.PlayOnThisDevice()).Checked(on).Chosen() {
			a.setMonitorOn(!on)
		}
	})
}

func (a *App) hostPanel(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	card(c, func() {
		ui.Text(c, capitalize(hostState(s, l))).FontSize(20).Bold()
		ui.Text(c, hostSubline(s, l)).FontSize(12).TextColor(t.TextMuted)
		if !s.captureAvailable {
			ui.Text(c, l.CaptureUnavailable()).FontSize(11).TextColor(t.Warning)
		}

		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			on := s.liveMode
			if ui.Switch(c.Key("live-mode"), &on).Changed() {
				a.setLiveMode(on)
			}
			ui.Text(c, l.LiveMode()).FontSize(12)
		})
		ui.Text(c, l.LiveModeHint()).FontSize(11).TextColor(t.TextMuted)

		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			switch {
			case !s.hostRunning:
				start := ui.PrimaryButton(c.Key("host-start"), l.StartHost()).Disabled(!s.captureAvailable)
				if start.Clicked() {
					a.startHost()
				}
			case s.hostRunning && s.host.Live:
				if ui.Button(c.Key("host-stop"), l.StopHost()).Clicked() {
					a.stopHost()
				}
			case s.host.Started:
				if ui.PrimaryButton(c.Key("session-stop"), l.StopSession()).Clicked() {
					a.stopSession()
				}
				if ui.Button(c.Key("host-stop"), l.StopHost()).Clicked() {
					a.stopHost()
				}
			case len(s.host.Clients) > 0:
				if ui.PrimaryButton(c.Key("session-start"), l.StartSession()).Clicked() {
					a.startSession()
				}
				if ui.Button(c.Key("host-stop"), l.StopHost()).Clicked() {
					a.stopHost()
				}
			default:
				if ui.Button(c.Key("host-stop"), l.StopHost()).Clicked() {
					a.stopHost()
				}
			}
		})

		if s.captureActive && runtime.GOOS != "windows" {
			ui.Text(c, l.SystemAudioMuted()).FontSize(11).TextColor(t.Warning)
		}
		if s.host.LastError != "" {
			ui.Text(c, s.host.LastError).FontSize(12).TextColor(t.Danger)
		}
		if s.advertiseErr != "" {
			ui.Text(c, s.advertiseErr).FontSize(12).TextColor(t.Danger)
		}
		if s.hostErr != "" {
			ui.Text(c, s.hostErr).FontSize(12).TextColor(t.Danger)
		}

		ui.Collapsible(c, l.Details(), &a.detailsOpen, func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, l.BindAddress()).FontSize(12).TextColor(t.TextMuted).Width(86)
				addr := ui.TextInput(c.Key("host-addr"), &a.hostAddr).
					Placeholder(l.HostAddrPlaceholder()).Grow(1)
				if s.hostRunning {
					addr.Disabled(true)
				}
			})
			stat(c, l.Address(), hostDisplayAddr(s, a.hostAddr))
			stat(c, l.Discovery(), advertiseState(s, l))
			stat(c, l.Source(), sourceState(s, l))
			stat(c, l.Clients(), fmt.Sprintf("%d", len(s.host.Clients)))
			for _, p := range s.host.Clients {
				ui.Text(c, l.PeerLine(p.Name, p.Remote, fmt.Sprintf("%d", p.Pings))).FontSize(12)
			}
			if s.hostRunning && s.host.Live {
				stat(c, l.LiveReceivers(), fmt.Sprintf("%d", s.liveReceivers))
			}
			if s.host.Started && !s.host.Live {
				until := time.Duration(s.host.StartAtNS - s.host.NowNS)
				if until < 0 {
					until = 0
				}
				stat(c, l.Timeline(), l.TimelineFrame(
					fmt.Sprintf("%d", s.host.NextFrame),
					until.Round(time.Millisecond).String(),
				))
			}
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, l.MonitorVolume()).FontSize(12).TextColor(t.TextMuted).Width(86)
				vol := s.volume
				if ui.Slider(c.Key("host-volume"), &vol, 0, 1).Label(l.MonitorVolume()).Grow(1).Changed() {
					a.setVolume(vol)
				}
			})
		})
	})
}

func (a *App) clientPanel(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	card(c, func() {
		ui.Text(c, clientHeadline(s, l)).FontSize(20).Bold()
		ui.Text(c, clientSubline(s, a.clientAddr, l)).FontSize(12).TextColor(t.TextMuted)

		switch {
		case s.connecting:
			// The headline and address carry the state; there is no cancel.
		case s.clientActive:
			ui.Row(c).Gap(8).Children(func() {
				if ui.Button(c.Key("client-stop"), l.Disconnect()).Clicked() {
					a.disconnectClient()
				}
			})
			a.clientDetails(c, s, l)
		default:
			a.hostChooser(c, s, l)
		}

		if s.client.Err != "" {
			ui.Text(c, s.client.Err).FontSize(12).TextColor(t.Danger)
		}
		if s.clientErr != "" {
			ui.Text(c, s.clientErr).FontSize(12).TextColor(t.Danger)
		}
		if s.clientRefused {
			ui.Text(c, l.ConnectionRefusedHint()).FontSize(11).TextColor(t.Warning)
		}
		if s.live && s.liveStats.Packets == 0 {
			ui.Text(c, l.LiveNoData()).FontSize(11).TextColor(t.Warning)
		}
		if s.playerStats.Bluetooth {
			ui.Text(c, l.BluetoothWarning()).FontSize(11).TextColor(t.Warning)
		}
	})
}

func (a *App) hostChooser(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	if s.discoveryOn {
		ui.Text(c, l.NearbyHosts()).FontSize(13).Bold()
		hosts := usableHosts(s.discovered)
		if len(hosts) == 0 {
			ui.Text(c, l.SearchingHosts()).FontSize(11).TextColor(t.TextMuted)
			ui.Text(c, l.DiscoveryHint()).FontSize(11).TextColor(t.TextMuted)
		}
		for _, host := range hosts {
			addr := host.Addr()
			name := host.Name
			if name == "" {
				name = addr
			}
			row := ui.ButtonBase(c.Key("discovered-"+addr)).FillWidth().Gap(8).
				Padding(10, 12).Radius(8).Border(1, t.Border).Background(t.Background)
			row.Children(func() {
				ui.Column(c).Grow(1).Gap(2).Children(func() {
					ui.Text(c, name).FontSize(14)
					ui.Text(c, addr).FontSize(11).TextColor(t.TextMuted)
				})
				ui.Text(c, "›").FontSize(18).TextColor(t.TextMuted)
			})
			if row.Clicked() {
				a.mu.Lock()
				a.clientAddr = addr
				a.mu.Unlock()
				a.connectClient()
			}
		}
		if s.discoveryErr != "" {
			ui.Text(c, s.discoveryErr).FontSize(11).TextColor(t.Danger)
		}
	}
	ui.Collapsible(c, l.EnterAddress(), &a.showAddress, func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("client-addr"), &a.clientAddr).
				Placeholder(l.ClientAddrPlaceholder()).Grow(1)
			if ui.PrimaryButton(c.Key("client-start"), l.ConnectHost()).Clicked() {
				a.connectClient()
			}
		})
	})
}

func (a *App) clientDetails(c *ui.Context, s viewState, l locales.Messages) {
	t := c.Theme()
	ui.Collapsible(c, l.Details(), &a.detailsOpen, func() {
		if s.live {
			st := s.liveStats
			stat(c, l.LiveMode(), l.LiveOn())
			stat(c, l.LiveBuffer(), fmt.Sprintf("%.1f ms", st.BufferMS))
			stat(c, l.LiveTarget(), fmt.Sprintf("%.0f ms", st.TargetMS))
			stat(c, l.OutputBuffer(), fmt.Sprintf("%.1f ms", st.LeadMS))
			stat(c, l.LiveLost(), fmt.Sprintf("%d", st.Lost))
			stat(c, l.Underruns(), fmt.Sprintf("%d", st.Underruns))
			stat(c, l.OutputUnderruns(), fmt.Sprintf("%d", st.OutputUnderruns))
		} else if s.client.Synced {
			stat(c, l.ClockOffset(), fmt.Sprintf("%+.3f ms", s.client.OffsetMS))
			stat(c, l.ClockRTT(), fmt.Sprintf("%.3f ms", s.client.RTTMS))
		} else {
			stat(c, l.Clock(), l.Syncing())
		}
		if !s.live && s.client.Started {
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
			}
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			on := s.monitorOn
			if ui.Switch(c.Key("monitor"), &on).Changed() {
				a.setMonitorOn(on)
			}
			ui.Text(c, l.PlayOnThisDevice()).FontSize(12)
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, l.MonitorVolume()).FontSize(12).TextColor(t.TextMuted).Width(86)
			vol := s.volume
			if ui.Slider(c.Key("volume"), &vol, 0, 1).Label(l.MonitorVolume()).Grow(1).Changed() {
				a.setVolume(vol)
			}
		})
	})
}

func card(c *ui.Context, body func()) {
	t := c.Theme()
	ui.Column(c).FillWidth().Padding(16).Gap(10).Radius(12).
		Background(t.Surface).Border(1, t.Border).Children(body)
}

func stat(c *ui.Context, label, value string) {
	t := c.Theme()
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted).Width(86)
		ui.Text(c, value).FontSize(12).Grow(1)
	})
}

func capitalize(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

func hostState(s viewState, l locales.Messages) string {
	switch {
	case s.host.Live && s.hostRunning:
		return l.LiveMode()
	case s.host.Started:
		return l.HostSessionRunning()
	case s.hostRunning:
		return l.HostListening()
	default:
		return l.HostStopped()
	}
}

func hostDisplayAddr(s viewState, configured string) string {
	if s.host.Addr != "" {
		return s.host.Addr
	}
	return configured
}

func hostSubline(s viewState, l locales.Messages) string {
	switch {
	case !s.hostRunning:
		return l.ListenHint()
	case s.host.Live && s.hostRunning:
		if s.liveReceivers > 0 {
			return l.LiveSending(fmt.Sprintf("%d", s.liveReceivers))
		}
		return l.LiveWaiting()
	case s.host.Started:
		return l.SessionLive()
	case len(s.host.Clients) == 0:
		return l.WaitingClients()
	default:
		return l.ReadySession()
	}
}

func clientHeadline(s viewState, l locales.Messages) string {
	switch {
	case s.connecting:
		return l.Connecting()
	case s.clientConnected:
		return capitalize(l.StateConnected())
	case s.clientActive:
		return capitalize(l.StateLost())
	default:
		return l.ChooseHost()
	}
}

func clientSubline(s viewState, addr string, l locales.Messages) string {
	if s.connecting || s.clientActive {
		if addr != "" {
			return addr
		}
	}
	return l.ChooseHostHint()
}

func outState(s viewState, l locales.Messages) string {
	switch s.outKind {
	case "native":
		return l.OutputNative()
	case "live":
		return l.OutputLive()
	case "development":
		return l.OutputDevelopment()
	default:
		return l.NotOpen()
	}
}

func sourceState(s viewState, l locales.Messages) string {
	if s.captureActive {
		return l.SourceSystem()
	}
	return l.SourceSystemReady()
}

// --- actions ---------------------------------------------------------------

func (a *App) startHost() {
	a.mu.Lock()
	if a.srv != nil {
		a.mu.Unlock()
		return
	}
	if !a.captureAvailable {
		a.hostErr = "system audio capture is unavailable"
		a.mu.Unlock()
		a.invalidate()
		return
	}
	addr := a.hostAddr
	liveMode := a.liveMode
	a.mu.Unlock()

	port := addrPort(addr)
	if port == 0 {
		port = 47832
	}

	// Capture starts with the session, not with the listener: a process tap
	// mutes the Mac's own output while it runs.
	srv := host.New(host.Config{
		Addr:       addr,
		Name:       "uniform-host",
		SampleRate: 48000,
		Channels:   2,
		Chunk:      20 * time.Millisecond,
		Prebuffer:  2 * time.Second,
		Source:     host.NewSilenceSource(),
		Clock:      a.clk,
		Monitor:    a.hostMonitorChunk,
		OnClient:   a.startSession,
		Live:       liveMode,
		LivePort:   port,
	})
	if err := srv.Start(); err != nil {
		a.mu.Lock()
		a.hostErr = err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}

	var sender *live.Sender
	if liveMode {
		var err error
		sender, err = live.NewSender(fmt.Sprintf(":%d", port), 48000, 2)
		if err != nil {
			srv.Stop()
			a.mu.Lock()
			a.hostErr = err.Error()
			a.mu.Unlock()
			a.invalidate()
			return
		}
	}

	a.mu.Lock()
	a.srv = srv
	a.liveSender = sender
	a.hostErr = ""
	a.mu.Unlock()
	if sender != nil {
		sender.SetOnChange(a.onLiveReceivers)
	}
	a.startAdvertising(srv.Addr(), liveMode)
	a.invalidate()
}

func (a *App) stopHost() {
	a.stopAdvertising()
	a.stopHostMonitor()
	a.mu.Lock()
	srv := a.srv
	a.srv = nil
	capture := a.captureSrc
	a.captureSrc = nil
	sender := a.liveSender
	a.liveSender = nil
	liveCap := a.liveCapture
	a.liveCapture = nil
	liveCancel := a.liveCancel
	a.liveCancel = nil
	cli := a.cli
	a.cli = nil
	out := a.out
	a.out = nil
	a.nativeOut = nil
	a.liveOut = nil
	a.outKind = ""
	a.mu.Unlock()

	if liveCancel != nil {
		liveCancel()
	}
	if liveCap != nil {
		go liveCap.Close()
	}
	if sender != nil {
		go sender.Close()
	}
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
	a.sessionStartMu.Lock()
	defer a.sessionStartMu.Unlock()

	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv == nil {
		return
	}
	snap := srv.Snapshot()
	if !snap.Running || snap.Started || snap.Live {
		return
	}

	a.mu.Lock()
	stale := a.captureSrc
	a.captureSrc = nil
	a.mu.Unlock()
	if stale != nil {
		go stale.Close()
	}

	c, err := syscapture.New(a.clk)
	if err != nil {
		_ = srv.SetSource(host.NewSilenceSource())
		a.mu.Lock()
		a.hostErr = "system audio capture: " + err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}
	capture := host.NewCaptureSource(c)
	if err := srv.SetSource(capture); err != nil {
		_ = capture.Close()
		_ = srv.SetSource(host.NewSilenceSource())
		a.mu.Lock()
		a.hostErr = "system audio capture: " + err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}

	monitor := a.newHostMonitor()
	if err := srv.StartSession(); err != nil {
		a.stopHostMonitor()
		_ = capture.Close()
		_ = srv.SetSource(host.NewSilenceSource())
		a.mu.Lock()
		a.hostErr = err.Error()
		a.mu.Unlock()
	} else {
		if monitor != nil {
			a.runHostMonitor(monitor, srv.Snapshot().StartAtNS)
		}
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
		_ = srv.SetSource(host.NewSilenceSource())
	}
	a.stopHostMonitor()
	if capture != nil {
		go capture.Close()
	}
	a.invalidate()
}

// setLiveMode switches the Listen panel between synchronized sessions and the
// real-time speaker stream. The mode is fixed while the host is running.
func (a *App) setLiveMode(on bool) {
	a.mu.Lock()
	if a.srv != nil {
		a.mu.Unlock()
		return
	}
	a.liveMode = on
	a.hostErr = ""
	a.mu.Unlock()
	a.invalidate()
}

// onLiveReceivers starts capture when the first receiver registers and stops
// it when the last one times out, so nothing is captured while idle.
func (a *App) onLiveReceivers(n int) {
	if n > 0 {
		a.startLiveCapture()
	} else {
		a.stopLiveCapture()
	}
	a.invalidate()
}

func (a *App) startLiveCapture() {
	a.mu.Lock()
	if a.liveCapture != nil || a.liveSender == nil {
		a.mu.Unlock()
		return
	}
	clk := a.clk
	sender := a.liveSender
	a.mu.Unlock()

	c, err := syscapture.New(clk)
	if err != nil {
		a.mu.Lock()
		a.hostErr = "system audio capture: " + err.Error()
		a.mu.Unlock()
		a.invalidate()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())

	a.mu.Lock()
	if a.liveCapture != nil || a.liveSender != sender {
		a.mu.Unlock()
		cancel()
		_ = c.Close()
		return
	}
	a.liveCapture = c
	a.liveCancel = cancel
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			current := a.liveCapture == c
			if current {
				a.liveCapture = nil
				a.liveCancel = nil
			}
			a.mu.Unlock()
			if current {
				_ = c.Close()
			}
		}()
		for chunk, err := range c.Chunks(ctx) {
			if err != nil {
				a.mu.Lock()
				a.hostErr = "system audio capture: " + err.Error()
				a.mu.Unlock()
				a.invalidate()
				return
			}
			sender.Send(chunk.Samples, chunk.HostNS)
		}
	}()
}

func (a *App) stopLiveCapture() {
	a.mu.Lock()
	c := a.liveCapture
	cancel := a.liveCancel
	a.liveCapture = nil
	a.liveCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c != nil {
		go c.Close()
	}
}

func (a *App) connectClient() {
	a.startDiscovery()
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
	a.liveOut = nil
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
	livep := a.liveOut
	on := a.monitorOn
	vol := a.volume
	if cli != nil && out == nil {
		w := cli.Welcome()
		if w.Live {
			addr := cli.LiveAddr()
			if addr != "" {
				if recv, err := live.NewReceiver(addr, w.SampleRate, w.Channels); err == nil {
					if lp, err := live.NewPlayer(recv, a.clk); err == nil {
						// Start right away so the device timeline
						// keeps moving; muting is a volume change.
						if err := lp.Start(); err == nil {
							livep = lp
							out = lp
							a.liveOut = lp
							a.outKind = "live"
						} else {
							lp.Close()
						}
					} else {
						recv.Close()
					}
				}
			}
			if out == nil {
				a.clientErr = "real-time playback is unavailable on this device"
			}
		}
		if out == nil && !w.Live {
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
	if livep != nil {
		if on {
			livep.SetVolume(vol)
		} else {
			livep.SetVolume(0)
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
	volume := a.volume
	a.mu.Unlock()
	a.applyMonitor()
	a.setHostMonitorVolume(on, volume)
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
	a.detailsOpen = false
	a.showAddress = false
	a.mu.Unlock()

	switch old {
	case modeListen:
		a.stopHost()
	case modeConnect:
		a.disconnectClient()
		a.stopDiscovery()
	}
	if mode == modeConnect {
		a.startDiscovery()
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
	livep := a.liveOut
	on := a.monitorOn
	a.mu.Unlock()
	a.setHostMonitorVolume(on, v)
	if out == nil {
		return
	}
	if (native != nil || livep != nil) && !on {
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
	captureActive    bool
	captureAvailable bool
	volume           float64
	hostErr          string
	clientErr        string
	clientRefused    bool
	outKind          string
	nativeOut        bool
	playerStats      engine.PlayerStats
	live             bool
	liveMode         bool
	liveRunning      bool
	liveReceivers    int
	liveStats        live.PlayerStats
	discovered       []discovery.Service
	discoveryOn      bool
	discoveryErr     string
	advertising      bool
	advertiseName    string
	advertiseErr     string
}

func (a *App) snapshot() viewState {
	a.mu.Lock()
	srv := a.srv
	cli := a.cli
	browser := a.browser
	advertiser := a.advertiser
	sender := a.liveSender
	liveOut := a.liveOut
	st := viewState{
		hostRunning:      srv != nil,
		clientActive:     cli != nil,
		mode:             a.mode,
		connecting:       a.connecting,
		monitorOn:        a.monitorOn,
		captureActive:    a.captureSrc != nil || a.liveCapture != nil,
		captureAvailable: a.captureAvailable,
		volume:           a.volume,
		hostErr:          a.hostErr,
		clientErr:        a.clientErr,
		clientRefused:    strings.Contains(a.clientErr, "connection refused"),
		outKind:          a.outKind,
		nativeOut:        a.nativeOut != nil,
		liveMode:         a.liveMode,
		discoveryOn:      browser != nil,
		discoveryErr:     a.discoveryErr,
		advertising:      advertiser != nil,
		advertiseName:    a.advertiseName,
		advertiseErr:     a.advertiseErr,
	}
	native := a.nativeOut
	a.mu.Unlock()

	if browser != nil {
		st.discovered = browser.Services()
		if err := browser.Err(); err != "" {
			st.discoveryErr = err
		}
	}
	if advertiser != nil {
		if err := advertiser.Err(); err != "" {
			st.advertiseErr = err
		}
	}
	if sender != nil {
		st.liveRunning = true
		st.liveReceivers = sender.Count()
	}
	if liveOut != nil {
		st.live = true
		st.liveStats = liveOut.Stats()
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
	sender := a.liveSender
	liveCap := a.liveCapture
	liveCancel := a.liveCancel
	out := a.out
	browser := a.browser
	advertiser := a.advertiser
	a.srv = nil
	a.cli = nil
	a.captureSrc = nil
	a.liveSender = nil
	a.liveCapture = nil
	a.liveCancel = nil
	a.out = nil
	a.nativeOut = nil
	a.liveOut = nil
	a.outKind = ""
	a.browser = nil
	a.advertiser = nil
	a.mu.Unlock()

	if browser != nil {
		_ = browser.Close()
	}
	if advertiser != nil {
		_ = advertiser.Close()
	}
	a.stopHostMonitor()
	if liveCancel != nil {
		liveCancel()
	}
	if liveCap != nil {
		liveCap.Close()
	}
	if sender != nil {
		_ = sender.Close()
	}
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
