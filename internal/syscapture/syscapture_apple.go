//go:build darwin || ios

package syscapture

import (
	"uniform/internal/clock"
	"uniform/internal/engine"
)

// New returns the platform's system-audio capturer. Apple platforms use the
// Swift engine module, which also excludes Uniform's own output.
func New(clock.Clock) (engine.Capturer, error) {
	return engine.NewCapturer()
}
