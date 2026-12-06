//go:build !darwin && !ios && !windows

package syscapture

import (
	"errors"

	"uniform/internal/clock"
	"uniform/internal/engine"
)

// New is unsupported where the platform has no system-audio capture.
func New(clock.Clock) (engine.Capturer, error) {
	return nil, errors.ErrUnsupported
}
