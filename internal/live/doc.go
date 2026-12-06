// Package live carries the real-time speaker stream: one sender, any number
// of receivers, no shared timeline. Audio is sent as soon as it is captured
// in small UDP datagrams, and each receiver keeps only a few packets of
// latency while resampling to its own output clock.
//
// This is deliberately separate from the synchronized playback path: that
// one trades latency for a common timeline, while this one trades sync for
// latency.
package live
