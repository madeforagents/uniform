package host

// Source fills dst with interleaved int16 audio. It is called by the
// server's stream loop, never by a real-time audio thread.
type Source interface {
	Read(dst []int16) error
	Reset()
}

// SilenceSource fills dst with silence. It is the source before a session
// installs the system audio capture.
type SilenceSource struct{}

// NewSilenceSource returns a source of silence.
func NewSilenceSource() *SilenceSource { return &SilenceSource{} }

// Read fills dst with silence.
func (*SilenceSource) Read(dst []int16) error {
	clear(dst)
	return nil
}

// Reset does nothing.
func (*SilenceSource) Reset() {}
