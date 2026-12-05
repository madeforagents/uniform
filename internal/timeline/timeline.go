// Package timeline maps between a host clock and absolute audio frames.
package timeline

// Timeline is the session's shared clock: frame StartFrame is heard at
// EpochNS on the host clock, then Rate frames pass per second.
type Timeline struct {
	EpochNS    int64
	StartFrame int64
	Rate       int
}

// FrameAt returns the (possibly fractional) frame that should be heard at
// hostNS.
func (t Timeline) FrameAt(hostNS int64) float64 {
	if t.Rate <= 0 {
		return float64(t.StartFrame)
	}
	return float64(t.StartFrame) + float64(hostNS-t.EpochNS)*float64(t.Rate)/1e9
}

// HostAt returns the host time at which frame plays.
func (t Timeline) HostAt(frame float64) int64 {
	if t.Rate <= 0 {
		return t.EpochNS
	}
	return t.EpochNS + int64((frame-float64(t.StartFrame))*1e9/float64(t.Rate))
}

// Valid reports whether the timeline can be used.
func (t Timeline) Valid() bool {
	return t.Rate > 0
}
