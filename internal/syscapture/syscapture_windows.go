//go:build windows && (amd64 || arm64)

package syscapture

import (
	"uniform/internal/clock"
	"uniform/internal/engine"
)

// New returns a WASAPI loopback capturer of the default output.
func New(clk clock.Clock) (engine.Capturer, error) {
	return newWASAPILoopback(clk)
}
