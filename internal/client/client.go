// Package client connects to a host, estimates the host clock, and fills a
// jitter buffer with the session's audio.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"uniform/internal/clock"
	"uniform/internal/clocksync"
	"uniform/internal/jitter"
	"uniform/internal/proto"
	"uniform/internal/timeline"
)

// Config describes a client connection.
type Config struct {
	Addr string
	Name string
	// PingInterval is 200 ms by default.
	PingInterval time.Duration
	// Clock is the local monotonic clock used for ping timestamps. Wall
	// time by default; the native engine's clock when it is available.
	Clock clock.Clock
}

// Snapshot is a consistent view for the UI.
type Snapshot struct {
	Connected      bool
	Name           string
	Remote         string
	Synced         bool
	Samples        int
	OffsetMS       float64
	RTTMS          float64
	Started        bool
	Timeline       timeline.Timeline
	BufferedFrames int64
	BufferedMS     float64
	Underruns      int64
	LateChunks     int64
	Chunks         int64
	Bytes          int64
	LastChunkAgeMS float64
	Err            string
}

// Client is a connected receiver.
type Client struct {
	cfg  Config
	conn net.Conn

	writeMu sync.Mutex
	mu      sync.Mutex

	syncer   *clocksync.Syncer
	timeline timeline.Timeline
	buf      *jitter.Buffer

	rate      int
	channels  int
	name      string
	remote    string
	welcome   proto.Welcome
	connected bool
	started   bool
	chunks    int64
	bytes     int64
	lastChunk time.Time
	errText   string
	stop      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// Dial connects, says hello, and starts the clock and receive loops.
func Dial(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.Addr == "" {
		return nil, errors.New("client: empty address")
	}
	if cfg.Name == "" {
		cfg.Name = "device"
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = 200 * time.Millisecond
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.Wall()
	}

	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := proto.WriteJSON(conn, proto.TypeHello, proto.Hello{Name: cfg.Name}); err != nil {
		conn.Close()
		return nil, err
	}
	typ, payload, err := proto.ReadFrame(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if typ != proto.TypeWelcome {
		conn.Close()
		return nil, fmt.Errorf("client: welcome type %d", typ)
	}
	welcome, err := proto.DecodeJSON[proto.Welcome](payload)
	if err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	if welcome.SampleRate <= 0 || welcome.Channels <= 0 {
		conn.Close()
		return nil, errors.New("client: host sent no audio format")
	}

	c := &Client{
		cfg:       cfg,
		conn:      conn,
		syncer:    clocksync.New(64),
		buf:       jitter.New(welcome.SampleRate, welcome.Channels, 10),
		rate:      welcome.SampleRate,
		channels:  welcome.Channels,
		name:      cfg.Name,
		remote:    conn.RemoteAddr().String(),
		welcome:   welcome,
		connected: true,
		stop:      make(chan struct{}),
	}
	c.wg.Add(2)
	go c.readLoop()
	go c.pingLoop()
	return c, nil
}

// Close disconnects and waits for the loops.
func (c *Client) Close() {
	c.shutdown(nil)
	c.wg.Wait()
}

// ReadAt reads interleaved PCM frames at frame, silence where absent.
func (c *Client) ReadAt(frame int64, dst []int16) int {
	c.mu.Lock()
	buf := c.buf
	c.mu.Unlock()
	if buf == nil {
		return 0
	}
	return buf.ReadAt(frame, dst)
}

// Format returns the session's sample rate and channel count.
func (c *Client) Format() (rate, channels int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rate, c.channels
}

// Welcome returns the host's greeting. It is fixed for the connection, so no
// lock is needed.
func (c *Client) Welcome() proto.Welcome { return c.welcome }

// LiveAddr returns the UDP address of the host's live speaker stream, or ""
// when the host is running a synchronized session.
func (c *Client) LiveAddr() string {
	if !c.welcome.Live || c.welcome.LivePort <= 0 {
		return ""
	}
	host, _, err := net.SplitHostPort(c.remote)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(c.welcome.LivePort))
}

// Now returns the local clock in nanoseconds.
func (c *Client) Now() int64 { return c.cfg.Clock.Now() }

// ServerTime converts a local time to the host clock when an offset has
// been estimated. The session timeline is in host time, so the monitor and
// the native player convert through this before mapping frames.
func (c *Client) ServerTime(clientNS int64) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncer.ServerTime(clientNS)
}

// ClientTime converts a host time to the local clock when an offset has
// been estimated.
func (c *Client) ClientTime(serverNS int64) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncer.ClientTime(serverNS)
}

// BufferRange returns the absolute frames the jitter buffer holds, if any.
func (c *Client) BufferRange() (start, end int64, ok bool) {
	c.mu.Lock()
	buf := c.buf
	c.mu.Unlock()
	if buf == nil {
		return 0, 0, false
	}
	start, end = buf.Range()
	if end <= start {
		return 0, 0, false
	}
	return start, end, true
}

// Snapshot returns the state the UI draws.
func (c *Client) Snapshot() Snapshot {
	c.mu.Lock()
	snap := Snapshot{
		Connected: c.connected,
		Name:      c.name,
		Remote:    c.remote,
		Started:   c.started,
		Timeline:  c.timeline,
		Chunks:    c.chunks,
		Bytes:     c.bytes,
		Err:       c.errText,
	}
	if !c.lastChunk.IsZero() {
		snap.LastChunkAgeMS = float64(time.Since(c.lastChunk)) / float64(time.Millisecond)
	}
	snap.Samples = c.syncer.Len()
	if offset, rtt, ok := c.syncer.Estimate(); ok {
		snap.Synced = true
		snap.OffsetMS = float64(offset) / float64(time.Millisecond)
		snap.RTTMS = float64(rtt) / float64(time.Millisecond)
	}
	rate := c.rate
	buf := c.buf
	c.mu.Unlock()

	if buf != nil {
		st := buf.Stats()
		snap.BufferedFrames = st.BufferedFrames
		snap.Underruns = st.Underruns
		snap.LateChunks = st.LateChunks
		if rate > 0 {
			snap.BufferedMS = float64(st.BufferedFrames) * 1000 / float64(rate)
		}
	}
	return snap
}

func (c *Client) readLoop() {
	defer c.wg.Done()
	for {
		typ, payload, err := proto.ReadFrame(c.conn)
		if err != nil {
			c.shutdown(err)
			return
		}
		switch typ {
		case proto.TypePong:
			pong, err := proto.DecodeJSON[proto.Pong](payload)
			if err != nil {
				continue
			}
			c.mu.Lock()
			c.syncer.Add(pong.T0, pong.T1, pong.T2, c.cfg.Clock.Now())
			c.mu.Unlock()

		case proto.TypeStart:
			start, err := proto.DecodeJSON[proto.Start](payload)
			if err != nil {
				continue
			}
			c.mu.Lock()
			c.timeline = timeline.Timeline{
				EpochNS:    start.EpochNS,
				StartFrame: start.StartFrame,
				Rate:       start.SampleRate,
			}
			c.started = true
			c.chunks = 0
			c.bytes = 0
			c.lastChunk = time.Time{}
			if c.buf != nil {
				c.buf.Reset()
			}
			c.mu.Unlock()

		case proto.TypeAudio:
			audio, err := proto.UnmarshalAudio(payload)
			if err != nil {
				continue
			}
			c.mu.Lock()
			buf := c.buf
			c.mu.Unlock()
			if buf != nil {
				buf.Write(audio.FirstFrame, audio.Samples)
			}
			c.mu.Lock()
			c.chunks++
			c.bytes += int64(len(audio.Samples) * 2)
			c.lastChunk = time.Now()
			c.mu.Unlock()

		case proto.TypeStop:
			c.mu.Lock()
			c.started = false
			c.mu.Unlock()
		}
	}
}

func (c *Client) pingLoop() {
	defer c.wg.Done()
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()
	for {
		if err := c.sendPing(); err != nil {
			c.shutdown(err)
			return
		}
		select {
		case <-c.stop:
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) sendPing() error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return proto.WriteJSON(c.conn, proto.TypePing, proto.Ping{T0: c.cfg.Clock.Now()})
}

func (c *Client) shutdown(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.connected = false
		if err != nil && c.errText == "" {
			c.errText = err.Error()
		}
		c.mu.Unlock()
		close(c.stop)
		c.conn.Close()
	})
}
