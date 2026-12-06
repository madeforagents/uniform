//go:build windows && !amd64 && !arm64

package landsd

import "errors"

// NewAdvertiser is unsupported on 32-bit Windows.
func NewAdvertiser() (Advertiser, error) {
	return nil, errors.ErrUnsupported
}
