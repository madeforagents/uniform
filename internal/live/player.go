package live

import (
	"math"
	"sync"
	"time"
	"unsafe"

	"uniform/internal/clock"
	"uniform/internal/engine"
)

// Player renders a live receiver's buffer through the native engine. Unlike
// the synchronized player it has no timeline to follow: it keeps a small
// queue, resamples slightly to hold the queue at its target depth, and lets
// the audio device consume at its own rate.
type Player struct {
	recv *Receiver
	p    engine.Player

	rate      int
	channels  int
	outFrames int64
	target    int64
	lead      int64
	maxDepth  int64

	mu        sync.Mutex
	readFrame int64
	pushEnd   int64
	volume    float64
	started   bool
	underruns int64
	dropped   int64

	in  []int16
	out []int16

	quit chan struct{}
	done chan struct{}
	once sync.Once
}

// PlayerStats describes a live player's state for the UI.
type PlayerStats struct {
	BufferMS        float64
	TargetMS        float64
	LeadMS          float64
	Packets         int64
	Lost            int64
	Late            int64
	Underruns       int64
	DroppedFrames   int64
	OutputUnderruns int64
}

// NewPlayer creates the native output and starts the pump. Call Start to
// open the audio device.
func NewPlayer(recv *Receiver, clk clock.Clock) (*Player, error) {
	if recv == nil {
		return nil, engine.ErrNotConfigured
	}
	if clk == nil {
		clk = clock.Mono()
	}
	p, err := engine.NewPlayer()
	if err != nil {
		return nil, err
	}
	rate, channels := recv.Format()
	if err := p.Configure(rate, channels, 300); err != nil {
		_ = p.Close()
		return nil, err
	}
	p.SetTimeline(clk.Now(), 0)
	p.SetVolume(0.15)

	outFrames := int64(packetFrames(rate))
	target := int64(rate * recv.TargetMS() / 1000)
	lp := &Player{
		recv:      recv,
		p:         p,
		rate:      rate,
		channels:  channels,
		outFrames: outFrames,
		target:    target,
		lead:      int64(rate * 15 / 1000),
		maxDepth:  int64(rate * 120 / 1000),
		volume:    0.15,
		in:        make([]int16, (outFrames*2+4)*int64(channels)),
		out:       make([]int16, outFrames*int64(channels)),
		quit:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	go lp.pump()
	return lp, nil
}

// Start opens the audio engine and restores the volume.
func (p *Player) Start() error {
	p.mu.Lock()
	vol := p.volume
	p.mu.Unlock()
	if err := p.p.Start(); err != nil {
		return err
	}
	p.mu.Lock()
	p.started = true
	p.mu.Unlock()
	p.p.SetVolume(vol)
	return nil
}

// Pause silences the output. The pump keeps its position so resuming does
// not jump backwards.
func (p *Player) Pause() { p.p.SetVolume(0) }

// SetVolume sets the output gain.
func (p *Player) SetVolume(v float64) {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	p.mu.Lock()
	p.volume = v
	started := p.started
	p.mu.Unlock()
	if started {
		p.p.SetVolume(v)
	} else {
		p.p.SetVolume(0)
	}
}

// Close stops the pump, the data socket and the audio engine.
func (p *Player) Close() {
	p.once.Do(func() {
		close(p.quit)
	})
	<-p.done
	_ = p.recv.Close()
	_ = p.p.Close()
}

// Stats returns a consistent view of the live player.
func (p *Player) Stats() PlayerStats {
	p.mu.Lock()
	read := p.readFrame
	pushed := p.pushEnd
	underruns := p.underruns
	dropped := p.dropped
	p.mu.Unlock()

	playhead := p.p.Playhead()
	lead := pushed - playhead
	if lead < 0 {
		lead = 0
	}
	start, end := p.recv.Range()
	depth := end - read
	if depth < 0 {
		depth = 0
	}
	rs := p.recv.Stats()
	es := p.p.Stats()

	st := PlayerStats{
		BufferMS:        float64(depth) * 1000 / float64(p.rate),
		TargetMS:        float64(p.recv.TargetMS()),
		LeadMS:          float64(lead) * 1000 / float64(p.rate),
		Packets:         rs.Packets,
		Lost:            rs.Lost,
		Late:            rs.Late,
		Underruns:       underruns,
		DroppedFrames:   dropped,
		OutputUnderruns: es.Underruns,
	}
	if start >= end {
		st.BufferMS = 0
	}
	return st
}

func (p *Player) pump() {
	defer close(p.done)
	// Tick faster than one packet so a late tick can catch up; the lead
	// check keeps the ring from growing beyond a few milliseconds.
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-p.quit:
			return
		case <-ticker.C:
		}
		p.step()
	}
}

func (p *Player) step() {
	p.mu.Lock()
	started := p.started
	read := p.readFrame
	pushed := p.pushEnd
	p.mu.Unlock()
	if !started {
		return
	}

	playhead := p.p.Playhead()
	if pushed < playhead {
		pushed = playhead
	}
	// Keep only a few milliseconds queued in the engine; this is the part
	// of the latency that survives between pump ticks.
	if pushed-playhead >= p.lead {
		p.store(read, pushed)
		return
	}

	begin, end := p.recv.Range()
	if end <= begin {
		p.store(read, pushed)
		return
	}
	if read < begin {
		read = begin
	}
	if read >= end {
		// The queue ended or the stream restarted: continue from what is
		// held now rather than replaying old frames.
		read = begin
		pushed = playhead
	}
	depth := end - read
	if depth > p.maxDepth {
		drop := depth - p.target
		if drop > 0 {
			read += drop
			p.mu.Lock()
			p.dropped += drop
			p.mu.Unlock()
			depth = end - read
		}
	}
	if depth < 2 {
		p.store(read, pushed)
		return
	}

	// Hold the queue at the target depth by changing how many input frames
	// map to one output frame. ±0.5% is inaudible but absorbs clock drift.
	depthErr := float64(depth-p.target) / float64(p.target)
	ratio := 1 + 0.25*depthErr
	if ratio < 0.995 {
		ratio = 0.995
	}
	if ratio > 1.005 {
		ratio = 1.005
	}
	inFrames := int64(math.Round(float64(p.outFrames) * ratio))
	if inFrames < 1 {
		inFrames = 1
	}
	if inFrames+1 > depth {
		inFrames = depth - 1
	}
	if inFrames < 1 {
		p.store(read, pushed)
		return
	}

	frameSamples := (inFrames + 1) * int64(p.channels)
	if frameSamples > int64(len(p.in)) {
		p.in = make([]int16, frameSamples)
	}
	if n := p.recv.ReadAt(read, p.in[:frameSamples]); int64(n) < inFrames+1 {
		p.mu.Lock()
		p.underruns++
		p.mu.Unlock()
		p.store(read, pushed)
		return
	}

	p.resample(inFrames)
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&p.out[0])), len(p.out)*2)
	accepted, pushErr := p.p.Push(pushed, raw)
	if pushErr != nil || accepted <= 0 {
		if pushErr != nil {
			p.mu.Lock()
			p.underruns++
			p.mu.Unlock()
		}
		p.store(read, pushed)
		return
	}
	pushed += int64(accepted)
	if accepted == int(p.outFrames) {
		read += inFrames
	} else {
		// The ring was full; keep the fraction that made it through.
		kept := inFrames * int64(accepted) / p.outFrames
		read += kept
		p.mu.Lock()
		p.dropped += inFrames - kept
		p.mu.Unlock()
	}
	p.store(read, pushed)
}

// resample linearly interpolates inFrames input frames into outFrames output
// frames. in and out are interleaved.
func (p *Player) resample(inFrames int64) {
	ch := int64(p.channels)
	scale := float64(inFrames) / float64(p.outFrames)
	for i := int64(0); i < p.outFrames; i++ {
		pos := float64(i) * scale
		j := int64(pos)
		frac := float32(pos - float64(j))
		for c := int64(0); c < ch; c++ {
			a := p.in[j*ch+c]
			b := p.in[(j+1)*ch+c]
			p.out[i*ch+c] = int16(float32(a)*(1-frac) + float32(b)*frac)
		}
	}
}

func (p *Player) store(read, pushed int64) {
	p.mu.Lock()
	p.readFrame = read
	p.pushEnd = pushed
	p.mu.Unlock()
}
