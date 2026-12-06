//go:build !windows

package landsd

import "errors"

// NewAdvertiser is unsupported where a system DNS-SD responder is not wired
// up yet.
func NewAdvertiser() (Advertiser, error) {
	return nil, errors.ErrUnsupported
}
