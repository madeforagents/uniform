//go:build windows && !amd64 && !arm64

package syscapture

import (
	"errors"

	"uniform/internal/clock"
	"uniform/internal/engine"
)

// New is unsupported on 32-bit Windows, where the audio path is not built.
func New(clock.Clock) (engine.Capturer, error) {
	return nil, errors.ErrUnsupported
}
