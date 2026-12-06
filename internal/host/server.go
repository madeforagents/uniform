// Package host serves a live PCM timeline to several clients over TCP.
package host

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"time"

	"uniform/internal/clock"
	"uniform/internal/proto"
)

// Config describes a host server.
type Config struct {
	// Addr is the listen address, ":47832" by default.
	Addr string
	// Name is the name offered to clients.
	Name string
	// SampleRate and Channels describe the source.
	SampleRate int
	Channels   int
	// Chunk is how often audio is read and broadcast. 20 ms by default.
	Chunk time.Duration
	// Prebuffer is how far ahead the first session starts. 2 s by default.
	Prebuffer time.Duration
	// Source produces the audio. Silence by default; the app installs system
	// audio capture when a session starts.
	Source Source
	// Clock is the host clock used for pings and the session timeline. The
	// native engine's clock on Apple platforms; wall time by default.
	Clock clock.Clock
	// Monitor, when set, receives every chunk the session sends to its
	// clients, on the stream goroutine. It must return quickly.
	Monitor func(firstFrame, hostNS int64, samples []int16)
	// OnClient, when set, is called after a client has said hello and
	// received its welcome. The host uses it to start a session as soon as
	// a client connects.
	OnClient func()
	// Live streams a low-latency live speaker feed instead of a
	// synchronized timeline. LivePort is the UDP port receivers register on.
	Live     bool
	LivePort int
}

// Server is a running TCP host.
type Server struct {
	cfg Config

	mu        sync.Mutex
	ln        net.Listener
	closed    bool
	peers     map[*peer]struct{}
	started   bool
	sessionID string
	startAt   int64
	nextFrame int64
	startedAt time.Time
	stopCh    chan struct{}
	lastErr   string
}

// PeerInfo describes one connected client.
type PeerInfo struct {
	Name         string
	Remote       string
	Pings        int64
	ConnectedFor time.Duration
	since        time.Time
}

// Snapshot is a consistent view for the UI.
type Snapshot struct {
	Running     bool
	NowNS       int64
	Addr        string
	Started     bool
	SessionID   string
	StartAtNS   int64
	NextFrame   int64
	PrebufferMS int64
	Live        bool
	LivePort    int
	Clients     []PeerInfo
	LastError   string
}

// ErrNoClients is returned when a session starts with nobody connected.
var ErrNoClients = errors.New("host: no clients connected")

// New returns a server with defaults filled in.
func New(cfg Config) *Server {
	if cfg.Addr == "" {
		cfg.Addr = ":47832"
	}
	if cfg.Name == "" {
		cfg.Name = "host"
	}
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = 48000
	}
	if cfg.Channels <= 0 {
		cfg.Channels = 2
	}
	if cfg.Chunk <= 0 {
		cfg.Chunk = 20 * time.Millisecond
	}
	if cfg.Prebuffer <= 0 {
		cfg.Prebuffer = 2 * time.Second
	}
	if cfg.Prebuffer < 100*time.Millisecond {
		cfg.Prebuffer = 100 * time.Millisecond
	}
	if cfg.Source == nil {
		cfg.Source = NewSilenceSource()
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Wall()
	}
	return &Server{cfg: cfg, peers: make(map[*peer]struct{})}
}

// Now returns the host's clock in nanoseconds.
func (s *Server) Now() int64 { return s.cfg.Clock.Now() }

// Start listens for clients. It returns once the listener is open.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("host: stopped")
	}
	if s.ln != nil {
		return errors.New("host: already started")
	}
	s.sessionID = newID()
	ln, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	go s.acceptLoop(ln)
	return nil
}

// Addr returns the address clients can dial.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.cfg.Addr
}

// SetSource replaces the audio source for the next session. The caller
// keeps ownership of the old source. It fails while a session is running.
func (s *Server) SetSource(src Source) error {
	if src == nil {
		return errors.New("host: nil source")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("host: session already started")
	}
	s.cfg.Source = src
	return nil
}

// StartSession sends the common timeline and begins broadcasting audio.
// Clients must already be connected: a client that joins later receives no
// earlier frames and waits for the next session.
func (s *Server) StartSession() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ln == nil {
		return errors.New("host: not running")
	}
	if s.started {
		return errors.New("host: session already started")
	}
	if s.cfg.Live {
		return errors.New("host: live mode does not start a session")
	}
	if len(s.peers) == 0 {
		return ErrNoClients
	}

	pre := s.cfg.Prebuffer
	s.started = true
	s.startedAt = time.Now()
	s.startAt = s.cfg.Clock.Now() + int64(pre)
	s.nextFrame = 0
	s.sessionID = newID()
	s.lastErr = ""
	s.stopCh = make(chan struct{})
	stopCh := s.stopCh

	source := s.cfg.Source
	source.Reset()
	msg, err := proto.EncodeJSON(proto.TypeStart, proto.Start{
		EpochNS:    s.startAt,
		StartFrame: 0,
		SampleRate: s.cfg.SampleRate,
		Channels:   s.cfg.Channels,
		Prebuffer:  int64(pre / time.Millisecond),
	})
	if err != nil {
		s.started = false
		s.stopCh = nil
		return err
	}
	s.broadcastLocked(msg)

	go s.stream(stopCh, source)
	return nil
}

// StopSession ends the current session but keeps clients connected.
func (s *Server) StopSession() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopSessionLocked("stopped")
}

func (s *Server) stopSessionLocked(reason string) {
	if !s.started {
		return
	}
	s.started = false
	if s.stopCh != nil {
		close(s.stopCh)
		s.stopCh = nil
	}
	if msg, err := proto.EncodeJSON(proto.TypeStop, proto.Stop{Reason: reason}); err == nil {
		s.broadcastLocked(msg)
	}
}

// Stop closes the listener and every client.
func (s *Server) Stop() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
		s.ln = nil
	}
	s.stopSessionLocked("host stopped")
	peers := make([]*peer, 0, len(s.peers))
	for p := range s.peers {
		peers = append(peers, p)
	}
	s.mu.Unlock()

	for _, p := range peers {
		p.close()
	}
}

// Snapshot returns the state the UI draws.
func (s *Server) Snapshot() Snapshot {
	s.mu.Lock()
	snap := Snapshot{
		Running:     s.ln != nil && !s.closed,
		NowNS:       s.cfg.Clock.Now(),
		Addr:        s.cfg.Addr,
		Started:     s.started,
		SessionID:   s.sessionID,
		StartAtNS:   s.startAt,
		NextFrame:   s.nextFrame,
		PrebufferMS: int64(s.cfg.Prebuffer / time.Millisecond),
		Live:        s.cfg.Live,
		LivePort:    s.cfg.LivePort,
		LastError:   s.lastErr,
	}
	if s.ln != nil {
		snap.Addr = s.ln.Addr().String()
	}
	now := time.Now()
	for p := range s.peers {
		info := p.info()
		info.ConnectedFor = now.Sub(info.since)
		snap.Clients = append(snap.Clients, info)
	}
	s.mu.Unlock()
	sort.Slice(snap.Clients, func(i, j int) bool { return snap.Clients[i].Name < snap.Clients[j].Name })
	return snap
}

func (s *Server) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go s.serveConn(conn)
	}
}

func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	typ, payload, err := proto.ReadFrame(conn)
	if err != nil || typ != proto.TypeHello {
		return
	}
	hello, err := proto.DecodeJSON[proto.Hello](payload)
	if err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	name := hello.Name
	if name == "" {
		name = conn.RemoteAddr().String()
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	p := &peer{
		conn:  conn,
		name:  name,
		out:   make(chan []byte, 512),
		done:  make(chan struct{}),
		since: time.Now(),
		now:   s.cfg.Clock.Now,
	}
	s.peers[p] = struct{}{}
	welcome := proto.Welcome{
		Name:       s.cfg.Name,
		SessionID:  s.sessionID,
		SampleRate: s.cfg.SampleRate,
		Channels:   s.cfg.Channels,
		Live:       s.cfg.Live,
		LivePort:   s.cfg.LivePort,
	}
	if s.started {
		// A client that joins a running session missed the Start broadcast:
		// give it the same timeline before any audio reaches its queue.
		start := proto.Start{
			EpochNS:    s.startAt,
			StartFrame: 0,
			SampleRate: s.cfg.SampleRate,
			Channels:   s.cfg.Channels,
		}
		if msg, err := proto.EncodeJSON(proto.TypeStart, start); err == nil {
			p.send(msg)
		}
	}
	s.mu.Unlock()

	if err := proto.WriteJSON(conn, proto.TypeWelcome, welcome); err != nil {
		s.removePeer(p)
		p.close()
		return
	}

	go p.writer()
	if s.cfg.OnClient != nil && !s.cfg.Live {
		go s.cfg.OnClient()
	}
	p.readLoop()
	s.removePeer(p)
	p.close()
}

func (s *Server) removePeer(p *peer) {
	s.mu.Lock()
	delete(s.peers, p)
	if s.started && len(s.peers) == 0 {
		// Do not leave a session running with no listener: the next client
		// would connect into a stream it never saw the start of.
		s.stopSessionLocked("no clients")
	}
	s.mu.Unlock()
}

func (s *Server) stream(stopCh chan struct{}, source Source) {
	rate := s.cfg.SampleRate
	channels := s.cfg.Channels
	chunkFrames := int64(s.cfg.Chunk) * int64(rate) / int64(time.Second)
	if chunkFrames <= 0 {
		chunkFrames = int64(rate / 50)
	}
	frames := int(chunkFrames)
	samples := make([]int16, frames*channels)

	ticker := time.NewTicker(s.cfg.Chunk)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			if err := source.Read(samples); err != nil {
				s.failStream(stopCh, err)
				return
			}

			s.mu.Lock()
			if !s.started || s.stopCh != stopCh {
				s.mu.Unlock()
				return
			}
			first := s.nextFrame
			s.nextFrame += int64(frames)
			hostNS := s.startAt + first*int64(time.Second)/int64(rate)
			if s.cfg.Monitor != nil {
				s.cfg.Monitor(first, hostNS, samples)
			}
			msg, err := proto.EncodeAudio(proto.Audio{
				FirstFrame: first,
				HostNS:     hostNS,
				Samples:    samples,
			})
			if err == nil {
				s.broadcastLocked(msg)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Server) failStream(stopCh chan struct{}, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopCh != stopCh {
		return
	}
	s.lastErr = err.Error()
	s.started = false
	s.stopCh = nil
	close(stopCh)
	if msg, e := proto.EncodeJSON(proto.TypeStop, proto.Stop{Reason: err.Error()}); e == nil {
		s.broadcastLocked(msg)
	}
}

func (s *Server) broadcastLocked(msg []byte) {
	for p := range s.peers {
		p.send(msg)
	}
}

// --- peers -----------------------------------------------------------------

type peer struct {
	conn  net.Conn
	name  string
	out   chan []byte
	done  chan struct{}
	once  sync.Once
	since time.Time
	now   func() int64

	writeMu sync.Mutex
	mu      sync.Mutex
	pings   int64
}

func (p *peer) info() PeerInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	return PeerInfo{Name: p.name, Remote: p.conn.RemoteAddr().String(), Pings: p.pings, since: p.since}
}

func (p *peer) bumped() {
	p.mu.Lock()
	p.pings++
	p.mu.Unlock()
}

func (p *peer) send(msg []byte) {
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.out <- msg:
	default:
		// A client that cannot keep ten seconds of audio queued is gone.
		p.close()
	}
}

func (p *peer) writer() {
	for {
		select {
		case <-p.done:
			return
		case msg := <-p.out:
			p.writeMu.Lock()
			_ = p.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
			err := writeAll(p.conn, msg)
			p.writeMu.Unlock()
			if err != nil {
				p.close()
				return
			}
		}
	}
}

func (p *peer) readLoop() {
	for {
		typ, payload, err := proto.ReadFrame(p.conn)
		if err != nil {
			return
		}
		switch typ {
		case proto.TypePing:
			ping, err := proto.DecodeJSON[proto.Ping](payload)
			if err != nil {
				continue
			}
			pong := proto.Pong{T0: ping.T0, T1: p.now()}
			// Answer pings on this goroutine, under the same write lock as
			// audio, rather than behind the audio queue. T2 is taken after
			// the lock is held, so queueing does not look like network
			// latency.
			p.writeMu.Lock()
			pong.T2 = p.now()
			msg, encErr := proto.EncodeJSON(proto.TypePong, pong)
			if encErr == nil {
				_ = p.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
				encErr = writeAll(p.conn, msg)
			}
			p.writeMu.Unlock()
			if encErr != nil {
				p.close()
				return
			}
			if err != nil {
				p.close()
				return
			}
			p.bumped()
		}
	}
}

func (p *peer) close() {
	p.once.Do(func() {
		close(p.done)
		p.conn.Close()
	})
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}
