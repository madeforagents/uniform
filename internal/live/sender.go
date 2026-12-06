package live

import (
	"fmt"
	"net"
	"sync"
	"time"
)

// Sender streams captured PCM to every registered receiver. It owns the two
// datagram flows of a live session: audio out and registration in.
type Sender struct {
	conn     *net.UDPConn
	rate     int
	channels int
	frames   int

	mu        sync.Mutex
	peers     map[Token]*peerEntry
	buf       []byte
	bufNS     int64
	seq       uint32
	lastCount int
	onChange  func(int)

	quit chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

type peerEntry struct {
	addr     *net.UDPAddr
	lastSeen time.Time
}

// NewSender binds addr for both receiving registrations and sending audio.
// rate and channels describe the PCM the sender will be given.
func NewSender(addr string, rate, channels int) (*Sender, error) {
	if rate <= 0 {
		rate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	if addr == "" {
		addr = ":47832"
	}
	ua, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", ua)
	if err != nil {
		return nil, fmt.Errorf("live: listen %s: %w", addr, err)
	}
	frames := packetFrames(rate)
	s := &Sender{
		conn:     conn,
		rate:     rate,
		channels: channels,
		frames:   frames,
		peers:    make(map[Token]*peerEntry),
		quit:     make(chan struct{}),
	}
	s.wg.Add(2)
	go s.readLoop()
	go s.pruneLoop()
	return s, nil
}

// SetOnChange registers a callback fired when the number of receivers
// changes. It is called once immediately if receivers are already present.
func (s *Sender) SetOnChange(fn func(int)) {
	s.mu.Lock()
	s.onChange = fn
	n := len(s.peers)
	s.lastCount = n
	s.mu.Unlock()
	if fn != nil && n > 0 {
		fn(n)
	}
}

// Count returns the number of receivers currently registered.
func (s *Sender) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.peers)
}

// Addr returns the UDP address the sender is bound to, useful for tests and
// diagnostics.
func (s *Sender) Addr() string { return s.conn.LocalAddr().String() }

// Send splits pcm into 5 ms datagrams and sends them to every receiver.
// pcm must be interleaved little-endian int16 at the sender's format.
func (s *Sender) Send(pcm []byte, hostNS int64) {
	frameBytes := s.channels * 2
	if len(pcm) < frameBytes {
		return
	}
	if rem := len(pcm) % frameBytes; rem != 0 {
		pcm = pcm[:len(pcm)-rem]
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.peers) == 0 {
		// Nothing to send to; start the next stream at a clean sequence.
		s.buf = s.buf[:0]
		s.bufNS = 0
		s.seq = 0
		return
	}
	if len(s.buf) == 0 {
		s.bufNS = hostNS
	}
	s.buf = append(s.buf, pcm...)

	packetBytes := s.frames * frameBytes
	off := 0
	for len(s.buf)-off >= packetBytes {
		pkt := appendAudio(nil, s.seq, s.bufNS, s.channels, s.frames, s.buf[off:off+packetBytes])
		for _, p := range s.peers {
			_, _ = s.conn.WriteToUDP(pkt, p.addr)
		}
		s.seq++
		s.bufNS += int64(PacketMS) * int64(time.Millisecond)
		off += packetBytes
	}
	if off > 0 {
		rest := copy(s.buf, s.buf[off:])
		s.buf = s.buf[:rest]
	}
}

// Close stops the sender's loops and closes the socket.
func (s *Sender) Close() error {
	s.once.Do(func() {
		close(s.quit)
		_ = s.conn.Close()
	})
	s.wg.Wait()
	return nil
}

func (s *Sender) readLoop() {
	defer s.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, addr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		token, ok := parseRegister(buf[:n])
		if !ok {
			continue
		}
		s.mu.Lock()
		entry := s.peers[token]
		if entry == nil {
			entry = &peerEntry{addr: addr}
			s.peers[token] = entry
		}
		entry.addr = addr
		entry.lastSeen = time.Now()
		s.mu.Unlock()
		s.notify()
	}
}

func (s *Sender) pruneLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-ticker.C:
		}
		cutoff := time.Now().Add(-3 * time.Second)
		dropped := false
		s.mu.Lock()
		for token, p := range s.peers {
			if p.lastSeen.Before(cutoff) {
				delete(s.peers, token)
				dropped = true
			}
		}
		s.mu.Unlock()
		if dropped {
			s.notify()
		}
	}
}

func (s *Sender) notify() {
	s.mu.Lock()
	n := len(s.peers)
	changed := n != s.lastCount
	s.lastCount = n
	fn := s.onChange
	s.mu.Unlock()
	if changed && fn != nil {
		fn(n)
	}
}
