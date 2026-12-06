package live

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"uniform/internal/jitter"
)

// Receiver turns audio datagrams into a frame-indexed buffer. It registers
// with the sender once a second, drops datagrams that arrive too late, and
// lets the player decide how deep the buffer should be.
type Receiver struct {
	conn       *net.UDPConn
	host       *net.UDPAddr
	token      Token
	rate       int
	channels   int
	frames     int64
	targetMS   int
	buf        *jitter.Buffer
	pendingPCM []int16

	mu       sync.Mutex
	baseSet  bool
	baseSeq  uint32
	maxDelta int32
	packets  int64
	lost     int64

	quit chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

// Stats describes a receiver's counters.
type Stats struct {
	Packets  int64
	Lost     int64
	Late     int64
	BufferMS float64
	TargetMS float64
}

// NewReceiver connects the live data socket to hostAddr (IP:port) and starts
// registering.
func NewReceiver(hostAddr string, rate, channels int) (*Receiver, error) {
	if hostAddr == "" {
		return nil, errors.New("live: empty host address")
	}
	if rate <= 0 {
		rate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	host, err := net.ResolveUDPAddr("udp4", hostAddr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, fmt.Errorf("live: open udp: %w", err)
	}
	r := &Receiver{
		conn:     conn,
		host:     host,
		token:    NewToken(),
		rate:     rate,
		channels: channels,
		frames:   int64(packetFrames(rate)),
		targetMS: 20,
		buf:      jitter.New(rate, channels, 1),
		quit:     make(chan struct{}),
	}
	r.wg.Add(2)
	go r.registerLoop()
	go r.readLoop()
	return r, nil
}

// Format returns the stream's sample rate and channel count.
func (r *Receiver) Format() (rate, channels int) { return r.rate, r.channels }

// TargetMS is the playback depth the player aims for.
func (r *Receiver) TargetMS() int { return r.targetMS }

// Range returns the absolute frame span held, [start, end).
func (r *Receiver) Range() (start, end int64) { return r.buf.Range() }

// ReadAt fills dst with the frames beginning at frame, silence where absent.
func (r *Receiver) ReadAt(frame int64, dst []int16) int { return r.buf.ReadAt(frame, dst) }

// Stats returns a consistent copy of the receiver counters.
func (r *Receiver) Stats() Stats {
	st := Stats{TargetMS: float64(r.targetMS)}
	st.Packets = r.packetsLocked()
	st.Lost = r.lostLocked()
	bs := r.buf.Stats()
	st.Late = bs.LateChunks
	if start, end := r.buf.Range(); end > start && r.rate > 0 {
		st.BufferMS = float64(end-start) * 1000 / float64(r.rate)
	}
	return st
}

// Close stops registering and closes the socket.
func (r *Receiver) Close() error {
	r.once.Do(func() {
		close(r.quit)
		_ = r.conn.Close()
	})
	r.wg.Wait()
	return nil
}

func (r *Receiver) packetsLocked() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.packets
}

func (r *Receiver) lostLocked() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lost
}

func (r *Receiver) registerLoop() {
	defer r.wg.Done()
	reg := RegisterPacket(r.token)
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		_, _ = r.conn.WriteToUDP(reg, r.host)
		select {
		case <-r.quit:
			return
		case <-ticker.C:
		}
	}
}

func (r *Receiver) readLoop() {
	defer r.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, _, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		seq, _, channels, frames, pcm, ok := parseAudio(buf[:n])
		if !ok || channels != r.channels {
			continue
		}
		frame, reset := r.frameFor(seq)
		if frames != int(r.frames) {
			// The sender always packetizes at this rate; a different
			// size would break the sequence-to-frame mapping.
			continue
		}
		if reset {
			r.buf.Reset()
		}
		samples := r.decode(pcm)
		r.buf.Write(frame, samples)
	}
}

// frameFor maps a sequence number to an absolute frame. A jump far ahead
// means the stream restarted or the network stalled for a long time; either
// way the old buffer is not worth keeping.
func (r *Receiver) frameFor(seq uint32) (frame int64, reset bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.packets++
	if !r.baseSet {
		r.baseSet = true
		r.baseSeq = seq
		r.maxDelta = 0
		return 0, false
	}
	delta := int32(seq - r.baseSeq)
	if delta > 2000 || delta < -2000 {
		r.baseSeq = seq
		r.maxDelta = 0
		return 0, true
	}
	if delta > r.maxDelta+1 {
		r.lost += int64(delta - r.maxDelta - 1)
	}
	if delta > r.maxDelta {
		r.maxDelta = delta
	}
	return int64(delta) * r.frames, false
}

func (r *Receiver) decode(pcm []byte) []int16 {
	n := len(pcm) / 2
	if cap(r.pendingPCM) < n {
		r.pendingPCM = make([]int16, n)
	}
	samples := r.pendingPCM[:n]
	for i := range samples {
		samples[i] = int16(binary.LittleEndian.Uint16(pcm[i*2:]))
	}
	return samples
}
