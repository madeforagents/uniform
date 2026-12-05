package host

import (
	"math"
	"sync"
)

// Source fills dst with interleaved int16 audio. It is called by the
// server's stream loop, never by a real-time audio thread.
type Source interface {
	Read(dst []int16) error
	Reset()
}

// ToneSource is a quiet stereo sine wave, enough to hear that a client is
// receiving the stream and to eyeball buffer behavior.
type ToneSource struct {
	mu       sync.Mutex
	rate     int
	channels int
	freq     float64
	amp      float64
	phase    float64
}

// NewToneSource returns a sine source at rate and channels.
func NewToneSource(rate, channels int, freq float64) *ToneSource {
	if rate <= 0 {
		rate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	if freq <= 0 {
		freq = 440
	}
	return &ToneSource{rate: rate, channels: channels, freq: freq, amp: 0.12}
}

// Read fills dst with the next frames.
func (s *ToneSource) Read(dst []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	frames := len(dst) / s.channels
	for i := 0; i < frames; i++ {
		v := math.Sin(s.phase) * s.amp
		pcm := int16(v * 32767)
		for ch := 0; ch < s.channels; ch++ {
			dst[i*s.channels+ch] = pcm
		}
		s.phase += 2 * math.Pi * s.freq / float64(s.rate)
		if s.phase >= 2*math.Pi {
			s.phase -= 2 * math.Pi
		}
	}
	return nil
}

// Reset starts the wave at zero again.
func (s *ToneSource) Reset() {
	s.mu.Lock()
	s.phase = 0
	s.mu.Unlock()
}
