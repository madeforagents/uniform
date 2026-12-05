package host

import (
	"context"
	"encoding/binary"
	"sync"

	"uniform/internal/engine"
)

// CaptureSource turns the native system-audio capturer into a Source. The
// capturer runs on its own goroutine; Read hands the stream loop whatever
// has arrived and pads with silence while capture catches up.
type CaptureSource struct {
	cap    engine.Capturer
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	queue []int16
	err   error

	// maxSamples bounds the queue at two seconds of stereo audio; if the
	// consumer stalls, the oldest audio is useless and is dropped.
	maxSamples int
}

// NewCaptureSource starts capture from c.
func NewCaptureSource(c engine.Capturer) *CaptureSource {
	ctx, cancel := context.WithCancel(context.Background())
	s := &CaptureSource{
		cap:        c,
		cancel:     cancel,
		done:       make(chan struct{}),
		maxSamples: 48000 * 2 * 2,
	}
	go s.run(ctx)
	return s
}

func (s *CaptureSource) run(ctx context.Context) {
	defer close(s.done)
	for chunk, err := range s.cap.Chunks(ctx) {
		if err != nil {
			s.mu.Lock()
			if s.err == nil {
				s.err = err
			}
			s.mu.Unlock()
			return
		}
		if len(chunk.Samples) < 2 {
			continue
		}
		pcm := make([]int16, len(chunk.Samples)/2)
		for i := range pcm {
			pcm[i] = int16(binary.LittleEndian.Uint16(chunk.Samples[i*2:]))
		}
		s.mu.Lock()
		s.queue = append(s.queue, pcm...)
		if len(s.queue) > s.maxSamples {
			drop := len(s.queue) - s.maxSamples
			s.queue = append(s.queue[:0], s.queue[drop:]...)
		}
		s.mu.Unlock()
	}
}

// Read fills dst. Missing audio is silence, as the tone source would be.
func (s *CaptureSource) Read(dst []int16) error {
	s.mu.Lock()
	n := copy(dst, s.queue)
	s.queue = append(s.queue[:0], s.queue[n:]...)
	err := s.err
	s.mu.Unlock()
	for i := n; i < len(dst); i++ {
		dst[i] = 0
	}
	return err
}

// Reset drops audio captured before a new session.
func (s *CaptureSource) Reset() {
	s.mu.Lock()
	s.queue = s.queue[:0]
	s.mu.Unlock()
}

// Close stops capture and releases the native tap.
func (s *CaptureSource) Close() error {
	s.cancel()
	<-s.done
	return s.cap.Close()
}

// Err returns the capture error, if any.
func (s *CaptureSource) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
