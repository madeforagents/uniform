// Package jitter holds received audio by absolute frame index so a player
// can ask for the frame that should be heard now. Missing frames read as
// silence; chunks that arrive too late are dropped.
package jitter

import "sync"

// Stats describes a Buffer's state and counters.
type Stats struct {
	BufferedFrames int64
	CapacityFrames int64
	Writes         int64
	Underruns      int64
	LateChunks     int64
	Gaps           int64
	DroppedFrames  int64
}

// Buffer is a frame-indexed PCM buffer. Samples are interleaved int16.
type Buffer struct {
	mu        sync.Mutex
	rate      int
	channels  int
	maxFrames int64

	start  int64
	frames []int16
	stats  Stats
}

// New returns a buffer of about seconds of audio at rate and channels.
func New(rate, channels, seconds int) *Buffer {
	if rate <= 0 {
		rate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	if seconds <= 0 {
		seconds = 5
	}
	maxFrames := int64(rate) * int64(seconds)
	return &Buffer{
		rate:      rate,
		channels:  channels,
		maxFrames: maxFrames,
		stats:     Stats{CapacityFrames: maxFrames},
	}
}

// Write places samples at firstFrame. A gap before the chunk is filled with
// silence if it is within the buffer's capacity; a chunk wholly behind the
// buffer is dropped.
func (b *Buffer) Write(firstFrame int64, samples []int16) {
	ch := b.channels
	if ch <= 0 || len(samples) == 0 {
		return
	}
	frames := int64(len(samples) / ch)
	if frames == 0 {
		return
	}
	samples = samples[:frames*int64(ch)]

	b.mu.Lock()
	defer b.mu.Unlock()
	b.stats.Writes++

	if len(b.frames) == 0 {
		b.start = firstFrame
		b.frames = append(b.frames, samples...)
	} else {
		end := b.start + int64(len(b.frames)/ch)
		if firstFrame+frames <= b.start {
			b.stats.LateChunks++
			b.stats.DroppedFrames += frames
			return
		}

		if firstFrame > end {
			gap := firstFrame - end
			if gap > b.maxFrames {
				// Far ahead of what is held: start again there rather
				// than allocate an unbounded silence gap.
				b.stats.DroppedFrames += int64(len(b.frames) / ch)
				b.start = firstFrame
				b.frames = append(b.frames[:0], samples...)
				b.stats.Gaps++
			} else {
				b.frames = append(b.frames, make([]int16, int(gap)*ch)...)
				b.frames = append(b.frames, samples...)
				b.stats.Gaps++
			}
		} else {
			if firstFrame < b.start {
				skip := (b.start - firstFrame) * int64(ch)
				if skip >= int64(len(samples)) {
					b.stats.LateChunks++
					b.stats.DroppedFrames += frames
					return
				}
				samples = samples[skip:]
				firstFrame = b.start
				frames = int64(len(samples) / ch)
			}

			end = b.start + int64(len(b.frames)/ch)
			off := (firstFrame - b.start) * int64(ch)
			copyN := min(frames, end-firstFrame)
			if copyN > 0 {
				copy(b.frames[off:off+copyN*int64(ch)], samples[:copyN*int64(ch)])
			}
			if firstFrame+frames > end {
				b.frames = append(b.frames, samples[copyN*int64(ch):]...)
			}
		}
	}

	if int64(len(b.frames)/ch) > b.maxFrames {
		drop := int64(len(b.frames)/ch) - b.maxFrames
		b.start += drop
		b.frames = append(b.frames[:0], b.frames[int(drop)*ch:]...)
		b.stats.DroppedFrames += drop
	}
	b.stats.BufferedFrames = int64(len(b.frames) / ch)
}

// ReadAt fills dst with the frames beginning at frame. Frames not held are
// silence. It returns how many frames were actually held.
func (b *Buffer) ReadAt(frame int64, dst []int16) int {
	ch := b.channels
	if ch <= 0 || len(dst) == 0 {
		return 0
	}
	want := int64(len(dst) / ch)
	if want == 0 {
		return 0
	}
	for i := range dst {
		dst[i] = 0
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.frames) == 0 {
		b.stats.Underruns++
		return 0
	}
	end := b.start + int64(len(b.frames)/ch)
	if frame >= end || frame+want <= b.start {
		b.stats.Underruns++
		return 0
	}

	from := max(frame, b.start)
	to := min(frame+want, end)
	n := to - from
	srcOff := (from - b.start) * int64(ch)
	dstOff := (from - frame) * int64(ch)
	copy(dst[dstOff:dstOff+n*int64(ch)], b.frames[srcOff:srcOff+n*int64(ch)])
	if n < want {
		b.stats.Underruns++
	}
	return int(n)
}

// Stats returns a consistent copy of the counters.
func (b *Buffer) Stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.stats
	s.BufferedFrames = int64(len(b.frames) / b.channels)
	s.CapacityFrames = b.maxFrames
	return s
}

// Reset empties the buffer and its counters.
func (b *Buffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.start = 0
	b.frames = nil
	b.stats = Stats{CapacityFrames: b.maxFrames}
}

// StartFrame returns the absolute frame of the oldest sample held.
func (b *Buffer) StartFrame() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.start
}

// Range returns the absolute frame span held, [start, end), under one lock.
func (b *Buffer) Range() (start, end int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.frames) == 0 || b.channels <= 0 {
		return b.start, b.start
	}
	return b.start, b.start + int64(len(b.frames))/int64(b.channels)
}
