// Package nativeplayer feeds a client's jitter buffer to the native
// AVAudioSourceNode player. The player maps the host timeline to the audio
// device's playback timestamps, so frames are heard at the time the host
// scheduled them rather than when a Go audio callback happens to run.
package nativeplayer

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"uniform/internal/client"
	"uniform/internal/engine"
)

// ErrUnsupported reports that the native audio module is not built for this
// machine; callers should fall back to the development monitor.
var ErrUnsupported = errors.New("native player: engine module unavailable")

// Player is a native output for one client.
type Player struct {
	c *client.Client
	p engine.Player

	rate     int
	channels int

	mu      sync.Mutex
	volume  float64
	started bool

	stop chan struct{}
	done chan struct{}
}

// New makes a native player for the client and starts filling its ring.
func New(c *client.Client) (*Player, error) {
	p, err := engine.NewPlayer()
	if err != nil {
		return nil, ErrUnsupported
	}
	rate, channels := c.Format()
	if rate <= 0 || channels <= 0 {
		p.Close()
		return nil, errors.New("native player: no audio format")
	}
	// Leave a second beyond the 2 s prebuffer: the ring must not fill to
	// capacity at the session epoch, or the chunk crossing the boundary
	// would be dropped just as playback starts.
	if err := p.Configure(rate, channels, 3000); err != nil {
		p.Close()
		return nil, err
	}
	p.SetVolume(0.15)

	np := &Player{
		c:        c,
		p:        p,
		rate:     rate,
		channels: channels,
		volume:   0.15,
		started:  true,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go np.pump()
	return np, nil
}

// Start resumes rendering and restores the volume.
func (p *Player) Start() error {
	p.mu.Lock()
	p.started = true
	vol := p.volume
	p.mu.Unlock()
	if err := p.p.Start(); err != nil {
		return err
	}
	p.p.SetVolume(vol)
	return nil
}

// Pause silences the output but keeps the render timeline running, so
// resuming does not jump the play position or drain the ring.
func (p *Player) Pause() {
	p.mu.Lock()
	p.started = false
	p.mu.Unlock()
	p.p.SetVolume(0)
}

// SetVolume sets the output gain.
func (p *Player) SetVolume(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	p.mu.Lock()
	p.volume = v
	started := p.started
	p.mu.Unlock()
	if started {
		p.p.SetVolume(v)
	} else {
		p.p.SetVolume(0)
	}
}

// Close stops the pump and the audio engine.
func (p *Player) Close() {
	p.mu.Lock()
	select {
	case <-p.stop:
		p.mu.Unlock()
		return
	default:
	}
	close(p.stop)
	p.mu.Unlock()
	<-p.done
	p.p.Close()
}

// Stats returns the engine's counters.
func (p *Player) Stats() engine.PlayerStats { return p.p.Stats() }

// pump keeps the native ring one second ahead of the client's jitter
// buffer. It never runs on the audio thread.
func (p *Player) pump() {
	defer close(p.done)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	chunkFrames := int64(p.rate / 50) // 20 ms
	pcm := make([]int16, chunkFrames*int64(p.channels))
	var lastPushed, sessionEpoch, sessionStart int64
	haveSession := false

	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
		}

		snap := p.c.Snapshot()
		if !snap.Started || !snap.Timeline.Valid() || !snap.Synced || snap.Samples < 4 {
			continue
		}

		if !haveSession || snap.Timeline.EpochNS != sessionEpoch || snap.Timeline.StartFrame != sessionStart {
			localEpoch, ok := p.c.ClientTime(snap.Timeline.EpochNS)
			if !ok {
				continue
			}
			sessionEpoch = snap.Timeline.EpochNS
			sessionStart = snap.Timeline.StartFrame
			lastPushed = sessionStart
			haveSession = true
			p.p.SetTimeline(localEpoch, sessionStart)
		}

		// After an interruption the timeline keeps moving while rendering is
		// stopped. Jump to the frame that should play now instead of trying
		// to catch up through audio that is already in the past.
		if playhead := p.p.Playhead(); playhead > lastPushed {
			lastPushed = playhead
		}

		start, end, ok := p.c.BufferRange()
		if !ok {
			continue
		}
		if lastPushed < start {
			// Frames arrived too late to keep; jump to what is held.
			lastPushed = start
		}
		// Never run more than a second ahead of what has been pushed; the
		// ring holds two seconds and playback may be paused.
		limit := lastPushed + int64(p.rate)
		if end > limit {
			end = limit
		}

		for lastPushed < end {
			n := min(chunkFrames, end-lastPushed)
			buf := pcm[:n*int64(p.channels)]
			if got := p.c.ReadAt(lastPushed, buf); got <= 0 {
				break
			}
			// Both sides are little-endian.
			raw := unsafe.Slice((*byte)(unsafe.Pointer(&buf[0])), len(buf)*2)
			accepted, err := p.p.Push(lastPushed, raw)
			if err != nil {
				return
			}
			lastPushed += int64(accepted)
			if int64(accepted) < n {
				// The ring is full; retry the rest once playback moves.
				break
			}
		}
	}
}
