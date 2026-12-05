package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"uniform/internal/client"
	"uniform/internal/host"
	"uniform/internal/monitor"
)

// App is the window's state. The server and client do the work; App only
// wires them to the interface.
type App struct {
	win *mygo.Window

	mu         sync.Mutex
	srv        *host.Server
	cli        *client.Client
	mon        *monitor.Monitor
	hostAddr   string
	clientAddr string
	hostErr    string
	clientErr  string
	connecting bool
	monitorOn  bool
	volume     float64
}

func newApp() *App {
	return &App{
		hostAddr:   ":47832",
		clientAddr: "127.0.0.1:47832",
		monitorOn:  true,
		volume:     0.15,
	}
}

func (a *App) view(c *ui.Context) {
	t := c.Theme()
	s := a.snapshot()

	ui.Scroll(c).Fill().Padding(20).Gap(14).Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "Uniform").FontSize(26).Bold()
			ui.Text(c, "synchronized audio lab").FontSize(13).TextColor(t.TextMuted)
		})
		ui.Text(c, "Windows dev harness: real TCP, NTP-style clock sync, jitter buffer, and a fake tone source. The sample-accurate engine is the next step.").
			FontSize(12).TextColor(t.TextMuted)

		ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Stretch).Children(func() {
			a.hostCard(c, s)
			a.clientCard(c, s)
		})

		ui.Text(c, "For another machine: set the client address to this PC's LAN IP :47832 and allow Uniform through Windows Firewall.").
			FontSize(12).TextColor(t.TextMuted)
	})
}

func (a *App) hostCard(c *ui.Context, s viewState) {
	t := c.Theme()
	card(c, "Host", func() {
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

		stat(c, "State", hostState(s))
		stat(c, "Address", s.host.Addr)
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
			until := time.Duration(s.host.StartAtNS - time.Now().UnixNano())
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
	card(c, "Client", func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("client-addr"), &a.clientAddr).Placeholder("127.0.0.1:47832").Grow(1)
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

func card(c *ui.Context, title string, body func()) {
	t := c.Theme()
	ui.Column(c).Padding(16).Gap(10).Radius(12).
		Background(t.Surface).Border(1, t.Border).
		Grow(1).Basis(0).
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

// --- actions ---------------------------------------------------------------

func (a *App) startHost() {
	a.mu.Lock()
	if a.srv != nil {
		a.mu.Unlock()
		return
	}
	addr := a.hostAddr
	a.mu.Unlock()

	srv := host.New(host.Config{
		Addr:       addr,
		Name:       "uniform-host",
		SampleRate: 48000,
		Channels:   2,
		Chunk:      20 * time.Millisecond,
		Prebuffer:  2 * time.Second,
		Source:     host.NewToneSource(48000, 2, 440),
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
	cli := a.cli
	a.cli = nil
	mon := a.mon
	a.mon = nil
	a.mu.Unlock()

	if mon != nil {
		go mon.Close()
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
	a.mu.Unlock()
	if srv == nil {
		return
	}
	if err := srv.StartSession(); err != nil {
		a.mu.Lock()
		a.hostErr = err.Error()
		a.mu.Unlock()
	}
	a.invalidate()
}

func (a *App) stopSession() {
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv != nil {
		srv.StopSession()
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
		cli, err := client.Dial(ctx, client.Config{Addr: addr, Name: name})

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
	mon := a.mon
	a.cli = nil
	a.mon = nil
	a.mu.Unlock()

	if mon != nil {
		go mon.Close()
	}
	if cli != nil {
		go cli.Close()
	}
	a.invalidate()
}

func (a *App) applyMonitor() {
	a.mu.Lock()
	cli := a.cli
	mon := a.mon
	on := a.monitorOn
	vol := a.volume
	if on && cli != nil && mon == nil {
		mon = monitor.New(cli)
		a.mon = mon
	}
	a.mu.Unlock()
	if mon == nil {
		return
	}
	mon.SetVolume(vol)
	if on {
		mon.Start()
	} else {
		mon.Pause()
	}
}

func (a *App) setMonitorOn(on bool) {
	a.mu.Lock()
	a.monitorOn = on
	a.mu.Unlock()
	a.applyMonitor()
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
	mon := a.mon
	a.mu.Unlock()
	if mon != nil {
		mon.SetVolume(v)
	}
}

// --- snapshots -------------------------------------------------------------

type viewState struct {
	host            host.Snapshot
	client          client.Snapshot
	hostRunning     bool
	clientActive    bool
	clientConnected bool
	connecting      bool
	monitorOn       bool
	volume          float64
	hostErr         string
	clientErr       string
}

func (a *App) snapshot() viewState {
	a.mu.Lock()
	srv := a.srv
	cli := a.cli
	st := viewState{
		hostRunning:  srv != nil,
		clientActive: cli != nil,
		connecting:   a.connecting,
		monitorOn:    a.monitorOn,
		volume:       a.volume,
		hostErr:      a.hostErr,
		clientErr:    a.clientErr,
	}
	a.mu.Unlock()

	if srv != nil {
		st.host = srv.Snapshot()
		st.hostRunning = st.host.Running
	}
	if cli != nil {
		st.client = cli.Snapshot()
		st.clientConnected = st.client.Connected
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
	mon := a.mon
	a.srv = nil
	a.cli = nil
	a.mon = nil
	a.mu.Unlock()

	if mon != nil {
		mon.Close()
	}
	if cli != nil {
		cli.Close()
	}
	if srv != nil {
		srv.Stop()
	}
}
