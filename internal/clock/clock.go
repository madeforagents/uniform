// Package clock defines the time base shared by the protocol, the timeline
// and the native audio engine.
//
// Times are nanoseconds on any monotonic clock with an arbitrary origin.
// The origin does not matter: clock synchronization estimates the offset
// between two machines' clocks, and the session timeline is expressed in
// the host's. On Apple platforms the engine's clock is mach_absolute_time,
// the same clock an audio render callback reports, so playback needs no
// conversion.
package clock

import "time"

// Clock is a monotonic nanosecond clock.
type Clock interface {
	Now() int64
}

// Func adapts a function to a Clock.
type Func func() int64

// Now calls f.
func (f Func) Now() int64 { return f() }

// Wall is the legacy wall clock, UnixNano. It is the fallback where the
// native engine is unavailable.
func Wall() Clock {
	return Func(func() int64 { return time.Now().UnixNano() })
}

// Mono is a process-relative monotonic clock. Its first call is near zero.
func Mono() Clock {
	start := time.Now()
	return Func(func() int64 { return int64(time.Since(start)) })
}
