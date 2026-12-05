// Package clocksync estimates the offset between a client's clock and a
// host's clock from NTP-style four-timestamp samples.
//
// All times are nanoseconds on each machine's own monotonic-origin clock.
// A sample is taken when the client sends t0, the server receives t1,
// the server sends t2, and the client receives t3:
//
//	offset = ((t1 - t0) + (t2 - t3)) / 2
//	rtt    = (t3 - t0) - (t2 - t1)
//
// The offset is added to a client time to get the host time.
package clocksync

import (
	"sort"
	"sync"
)

// Sample is one four-timestamp exchange.
type Sample struct {
	T0 int64
	T1 int64
	T2 int64
	T3 int64
}

// RTT is the round trip beyond the server's own processing time.
func (s Sample) RTT() int64 {
	rtt := (s.T3 - s.T0) - (s.T2 - s.T1)
	if rtt < 0 {
		return 0
	}
	return rtt
}

// Offset is the host clock minus the client clock.
func (s Sample) Offset() int64 {
	return ((s.T1 - s.T0) + (s.T2 - s.T3)) / 2
}

// Syncer keeps recent samples and estimates an offset from the ones with
// the lowest round-trip times, where queuing and scheduling noise is
// smallest.
type Syncer struct {
	mu      sync.Mutex
	max     int
	samples []Sample
}

// New returns a Syncer holding at most max recent samples.
func New(max int) *Syncer {
	if max < 8 {
		max = 8
	}
	return &Syncer{max: max}
}

// Add records a sample and trims the oldest ones.
func (s *Syncer) Add(t0, t1, t2, t3 int64) Sample {
	sample := Sample{T0: t0, T1: t1, T2: t2, T3: t3}
	s.mu.Lock()
	s.samples = append(s.samples, sample)
	if len(s.samples) > s.max {
		s.samples = append(s.samples[:0], s.samples[len(s.samples)-s.max:]...)
	}
	s.mu.Unlock()
	return sample
}

// Len returns how many samples are held.
func (s *Syncer) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.samples)
}

// Estimate returns the median offset of the samples whose RTT is close to
// the best, the best RTT, and whether there was a sample.
func (s *Syncer) Estimate() (offset int64, rtt int64, ok bool) {
	s.mu.Lock()
	samples := append([]Sample(nil), s.samples...)
	s.mu.Unlock()
	if len(samples) == 0 {
		return 0, 0, false
	}

	best := samples[0].RTT()
	for _, sample := range samples[1:] {
		if sample.RTT() < best {
			best = sample.RTT()
		}
	}

	// Keep samples within half a millisecond of the best RTT (or within
	// half of the best, if that is larger). This favors the samples that
	// waited least in queues without throwing away all but one.
	slack := best / 2
	if slack < 500_000 {
		slack = 500_000
	}
	offsets := make([]int64, 0, len(samples))
	for _, sample := range samples {
		if sample.RTT() <= best+slack {
			offsets = append(offsets, sample.Offset())
		}
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	return offsets[len(offsets)/2], best, true
}

// ServerTime converts a client time to the host clock, when an estimate
// exists.
func (s *Syncer) ServerTime(clientNS int64) (int64, bool) {
	offset, _, ok := s.Estimate()
	if !ok {
		return 0, false
	}
	return clientNS + offset, true
}

// ClientTime converts a host time to the client clock, when an estimate
// exists.
func (s *Syncer) ClientTime(serverNS int64) (int64, bool) {
	offset, _, ok := s.Estimate()
	if !ok {
		return 0, false
	}
	return serverNS - offset, true
}
