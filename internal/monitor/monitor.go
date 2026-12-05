// Package monitor plays a client's jitter buffer through MyGo's audio
// output. It is a development monitor, not the sample-accurate playback
// path: the macOS/iOS client will use AVAudioSourceNode instead.
package monitor

import (
	"sync"
	"time"

	"github.com/egoist/mygo/audio"

	"uniform/internal/client"
)

// Monitor implements audio.Decoder over a client's jitter buffer.
type Monitor struct {
	c      *client.Client
	player *audio.Player

	rate     int
	channels int

	mu      sync.Mutex
	tmp     []int16
	once    sync.Once
	started bool
}

// New returns a paused monitor. Call Start to open the audio output.
func New(c *client.Client) *Monitor {
	rate, channels := c.Format()
	if rate <= 0 {
		rate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	m := &Monitor{c: c, rate: rate, channels: channels}
	m.player = audio.NewPlayer(m)
	return m
}

// Start opens the output and plays.
func (m *Monitor) Start() {
	m.mu.Lock()
	m.started = true
	m.mu.Unlock()
	m.player.SetVolume(0.15).Play()
}

// Pause stops consuming, keeping the player.
func (m *Monitor) Pause() {
	m.mu.Lock()
	m.started = false
	m.mu.Unlock()
	m.player.Pause()
}

// SetVolume sets the monitor's gain.
func (m *Monitor) SetVolume(v float64) {
	m.player.SetVolume(v)
}

// Close releases the player.
func (m *Monitor) Close() {
	m.once.Do(func() {
		m.mu.Lock()
		m.started = false
		m.mu.Unlock()
		m.player.Close()
	})
}

// SampleRate implements audio.Decoder.
func (m *Monitor) SampleRate() int { return m.rate }

// Channels implements audio.Decoder.
func (m *Monitor) Channels() int { return m.channels }

// Len implements audio.Decoder: the stream is endless.
func (m *Monitor) Len() int64 { return -1 }

// SetPosition implements audio.Decoder.
func (m *Monitor) SetPosition(frame int64) error { return nil }

// Read implements audio.Decoder. It maps the host timeline to the frames
// that should be heard now and returns silence where the buffer has none.
func (m *Monitor) Read(buf []float32) (int, error) {
	for i := range buf {
		buf[i] = 0
	}
	frames := len(buf) / m.channels
	if frames == 0 {
		return 0, nil
	}

	snap := m.c.Snapshot()
	if !snap.Started || !snap.Timeline.Valid() {
		return len(buf), nil
	}

	now := time.Now().UnixNano()
	if hostNow, ok := m.c.ServerTime(now); ok {
		now = hostNow
	}
	frame := int64(snap.Timeline.FrameAt(now))
	n := frames * m.channels
	m.mu.Lock()
	if cap(m.tmp) < n {
		m.tmp = make([]int16, n)
	}
	tmp := m.tmp[:n]
	m.c.ReadAt(frame, tmp)
	for i := 0; i < n; i++ {
		buf[i] = float32(tmp[i]) / 32768
	}
	m.mu.Unlock()
	return len(buf), nil
}
