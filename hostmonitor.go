package main

import (
	"unsafe"

	"uniform/internal/engine"
)

// newHostMonitor prepares the host's local delayed output. It is created
// before StartSession so it receives the first frame, then started with the
// session timeline once StartSession has chosen the epoch.
func (a *App) newHostMonitor() engine.Player {
	p, err := engine.NewPlayer()
	if err != nil {
		return nil
	}
	if err := p.Configure(48000, 2, 3000); err != nil {
		_ = p.Close()
		return nil
	}
	a.hostOutMu.Lock()
	a.hostOut = p
	a.hostOutMu.Unlock()
	return p
}

func (a *App) runHostMonitor(p engine.Player, startAt int64) {
	a.mu.Lock()
	on := a.monitorOn
	volume := a.volume
	a.mu.Unlock()
	if !on {
		volume = 0
	}
	p.SetTimeline(startAt, 0)
	p.SetVolume(volume)
	if err := p.Start(); err != nil {
		a.stopHostMonitor()
	}
}

// hostMonitorChunk receives the same PCM the host sends to its clients. The
// stream goroutine calls it, so it only copies into the player's ring and
// returns.
func (a *App) hostMonitorChunk(firstFrame int64, _ int64, samples []int16) {
	if len(samples) == 0 {
		return
	}
	a.hostOutMu.Lock()
	p := a.hostOut
	if p != nil {
		raw := unsafe.Slice((*byte)(unsafe.Pointer(&samples[0])), len(samples)*2)
		_, _ = p.Push(firstFrame, raw)
	}
	a.hostOutMu.Unlock()
}

func (a *App) stopHostMonitor() {
	a.hostOutMu.Lock()
	p := a.hostOut
	a.hostOut = nil
	if p != nil {
		_ = p.Close()
	}
	a.hostOutMu.Unlock()
}

func (a *App) setHostMonitorVolume(on bool, volume float64) {
	a.hostOutMu.Lock()
	p := a.hostOut
	if p != nil {
		if on {
			p.SetVolume(volume)
		} else {
			p.SetVolume(0)
		}
	}
	a.hostOutMu.Unlock()
}
