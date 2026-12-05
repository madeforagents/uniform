// Package engine is Uniform's native audio module. It owns the two things Go
// cannot do sample-accurately on Apple platforms: capturing system audio with
// CoreAudio process taps, and rendering the synchronized stream with
// AVAudioSourceNode.
//
// The module is built by mygo for macOS (and later iOS); on machines where
// the native library has not been built its constructors return
// errors.ErrUnsupported and the app falls back to the tone source and the
// development monitor.
package engine

import (
	"context"
	"errors"
	"io"
	"iter"
	"strings"

	"github.com/egoist/mygo/native"
)

// Errors returned by the implementation.
var (
	// ErrNoPermission means the user has not granted audio capture access.
	ErrNoPermission = native.NewError("no_permission")
	// ErrNotConfigured means the player was used before Configure.
	ErrNotConfigured = native.NewError("not_configured")
	// ErrClosed means the object was already closed.
	ErrClosed = native.NewError("closed")
	// ErrBusy means capture is already running.
	ErrBusy = native.NewError("busy")
)

// Unavailable reports whether err means the native implementation is not
// built for this machine, or the platform has none. Callers fall back to the
// development monitor instead of treating it as a failure.
func Unavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errors.ErrUnsupported) {
		return true
	}
	return strings.Contains(err.Error(), "is not built")
}

// Clock is the machine's monotonic host clock, in nanoseconds. On Apple
// platforms it is mach_absolute_time converted to nanoseconds, the same
// clock AVAudioSourceNode reports in its render timestamps. Offsets between
// devices are estimated from this clock, so its absolute origin does not
// matter.
//
//mygo:native
type Clock interface {
	// Now returns the current host time in nanoseconds.
	Now() int64
}

// Player is a sample-accurate output for one client stream.
//
// The host timeline is expressed in the Clock's time base. The render
// callback maps the audio device's playback timestamp through the timeline
// to an absolute frame number, reads that frame from a ring buffer, and
// emits silence when it is missing. Go pushes PCM ahead of the playback
// position with Push; it never calls into Go from the real-time thread.
//
//mygo:native
type Player interface {
	io.Closer

	// Configure sets the output format. It must be called before Start.
	Configure(rate, channels, capacityMS int) error
	// SetTimeline binds frame startFrame to epochNS on the host clock. It
	// may be called while playing to move to a new session.
	SetTimeline(epochNS, startFrame int64)
	// Push places interleaved PCM at firstFrame. pcm holds little-endian
	// int16 samples, as the wire format does. It returns how many frames
	// were accepted; frames outside the ring's window are dropped.
	Push(firstFrame int64, pcm []byte) (int, error)
	// Start opens the audio engine and renders until Pause or Close.
	Start() error
	// Pause stops rendering but keeps the ring and timeline.
	Pause()
	// SetVolume sets the output gain, from 0 to 1.
	SetVolume(volume float64)
	// Playhead returns the frame the timeline says should play now. It is
	// cheap enough to poll; Stats may query the audio route.
	Playhead() int64
	// Stats returns counters for the UI.
	Stats() PlayerStats
}

// PlayerStats describes a Player's state.
type PlayerStats struct {
	Playing        bool
	RenderFrame    int64
	BufferedFrames int64
	Underruns      int64
	LateFrames     int64
	DroppedFrames  int64
	// PlayheadFrame is the frame the timeline says should play now. It lets
	// the pump resynchronize after an interruption.
	PlayheadFrame int64
	// OutputName, OutputType and OutputLatencyMS describe the current audio
	// route on iOS; they are empty on macOS.
	OutputName      string
	OutputType      string
	OutputLatencyMS float64
	// Bluetooth reports a Bluetooth output, which adds latency the other
	// devices cannot compensate for.
	Bluetooth bool
}

// Capturer taps the system's audio output. The implementation excludes
// Uniform's own process, so playing a stream while capturing does not feed
// back into it.
//
//mygo:native
type Capturer interface {
	io.Closer

	// Chunks yields captured PCM, 48 kHz stereo little-endian int16,
	// interleaved. Each chunk carries the host time of its first frame. The
	// stream ends when ctx is canceled, Close is called, or capture fails.
	Chunks(ctx context.Context) iter.Seq2[Chunk, error]
}

// Chunk is one buffer of captured audio.
type Chunk struct {
	// HostNS is the host time at which Samples begins, in the Clock's time
	// base.
	HostNS int64
	// Samples is interleaved little-endian 16-bit PCM.
	Samples []byte
}
