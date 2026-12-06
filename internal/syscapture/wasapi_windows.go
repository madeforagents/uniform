//go:build windows && (amd64 || arm64)

package syscapture

import (
	"context"
	"encoding/binary"
	"fmt"
	"iter"
	"math"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"uniform/internal/clock"
	"uniform/internal/engine"
)

// WASAPI loopback captures what the default render endpoint plays. It does
// not mute the original output and cannot exclude this process, so the app
// must not play the host monitor through the same endpoint: it would feed
// back into the capture. The host therefore captures and streams, while the
// clients play; Windows hosts stay silent locally.

type guid struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

var (
	clsidMMDeviceEnumerator  = guid{0xbcde0395, 0xe52f, 0x467c, [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	iidIMMDeviceEnumerator   = guid{0xa95664d2, 0x9614, 0x4f35, [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	iidIAudioClient          = guid{0x1cb9ad4c, 0xdbfa, 0x4c32, [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidIAudioCaptureClient   = guid{0xc8adbd64, 0xe71e, 0x48a0, [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
	ksDataFormatSubtypePCM   = guid{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	ksDataFormatSubtypeFloat = guid{0x00000003, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}

	ole32                = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
)

const (
	clsctxAll                  = 0x17
	coinitMultithreaded        = 0
	eRender                    = 0
	eConsole                   = 0
	audclntShareModeShared     = 0
	audclntStreamFlagsLoopback = 0x00020000
	audclntBufferFlagsSilent   = 0x2
	rpcEChangedMode            = 0x80010106
	waveFormatExtensibleTag    = 0xfffe
	outputRate                 = 48000
	outputChannels             = 2
)

// waveFormat is the first 18 bytes of WAVEFORMATEX. Go pads the struct to
// 20 bytes, but the field offsets match the C layout; the extensible struct
// below spells out its own offsets.
type waveFormat struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	cbSize         uint16
}

// waveFormatExtensible is WAVEFORMATEXTENSIBLE. Its fields are spelled out
// instead of nesting waveFormat, whose Go padding would move wValidBits to
// the wrong offset.
type waveFormatExtensible struct {
	formatTag      uint16
	channels       uint16
	samplesPerSec  uint32
	avgBytesPerSec uint32
	blockAlign     uint16
	bitsPerSample  uint16
	cbSize         uint16
	validBits      uint16
	channelMask    uint32
	subFormat      guid
}

// Capturer is a WASAPI loopback stream. One goroutine owns the COM objects
// and its OS thread from open to close; Chunks only reads the queue it
// fills.
type Capturer struct {
	clk clock.Clock

	start     chan struct{}
	quit      chan struct{}
	out       chan engine.Chunk
	errs      chan error
	done      chan struct{}
	ready     chan error
	startOnce sync.Once
	closeOnce sync.Once
}

func newWASAPILoopback(clk clock.Clock) (engine.Capturer, error) {
	if clk == nil {
		clk = clock.Wall()
	}
	c := &Capturer{
		clk:   clk,
		start: make(chan struct{}),
		quit:  make(chan struct{}),
		out:   make(chan engine.Chunk, 64),
		errs:  make(chan error, 1),
		done:  make(chan struct{}),
		ready: make(chan error, 1),
	}
	go c.run()
	if err := <-c.ready; err != nil {
		<-c.done
		return nil, err
	}
	return c, nil
}

// Chunks yields captured 48 kHz stereo PCM. Capture starts on the first
// call, so audio from before the session is never queued.
func (c *Capturer) Chunks(ctx context.Context) iter.Seq2[engine.Chunk, error] {
	return func(yield func(engine.Chunk, error) bool) {
		c.startOnce.Do(func() { close(c.start) })
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.quit:
				return
			case <-c.done:
				select {
				case err := <-c.errs:
					yield(engine.Chunk{}, err)
				default:
				}
				return
			case chunk := <-c.out:
				if !yield(chunk, nil) {
					return
				}
			case err := <-c.errs:
				yield(engine.Chunk{}, err)
				return
			}
		}
	}
}

func (c *Capturer) Close() error {
	c.closeOnce.Do(func() { close(c.quit) })
	<-c.done
	return nil
}

func (c *Capturer) fail(err error) {
	select {
	case c.errs <- err:
	default:
	}
}

func (c *Capturer) emit(ch engine.Chunk) {
	// A consumer that stops reading must not block the capture thread.
	for {
		select {
		case c.out <- ch:
			return
		default:
		}
		select {
		case <-c.out:
			continue
		default:
		}
		select {
		case c.out <- ch:
		default:
		}
		return
	}
}

type loopback struct {
	enum    uintptr
	device  uintptr
	client  uintptr
	capture uintptr
	conv    *converter
}

func (l *loopback) close() {
	if l.capture != 0 {
		release(l.capture)
	}
	if l.client != 0 {
		release(l.client)
	}
	if l.device != 0 {
		release(l.device)
	}
	if l.enum != 0 {
		release(l.enum)
	}
}

func (c *Capturer) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)

	if own, err := coInitialize(); err != nil {
		c.ready <- err
		return
	} else if own {
		defer procCoUninitialize.Call()
	}

	lb, err := openLoopback()
	if err != nil {
		c.ready <- err
		return
	}
	defer lb.close()
	c.ready <- nil

	select {
	case <-c.start:
	case <-c.quit:
		return
	}
	select {
	case <-c.quit:
		return
	default:
	}

	if hr := comCall(lb.client, 10); failed(hr) { // IAudioClient::Start
		c.fail(hresult("IAudioClient.Start", hr))
		return
	}
	defer comCall(lb.client, 11) // IAudioClient::Stop

	for {
		select {
		case <-c.quit:
			return
		default:
		}

		var packets uint32
		hr := comCall(lb.capture, 5, uintptr(unsafe.Pointer(&packets))) // GetNextPacketSize
		if failed(hr) {
			c.fail(hresult("IAudioCaptureClient.GetNextPacketSize", hr))
			return
		}
		if packets == 0 {
			// Loopback delivers only while the endpoint renders audio.
			time.Sleep(5 * time.Millisecond)
			continue
		}

		for packets > 0 {
			if err := capturePacket(c, lb); err != nil {
				c.fail(err)
				return
			}
			hr = comCall(lb.capture, 5, uintptr(unsafe.Pointer(&packets)))
			if failed(hr) {
				c.fail(hresult("IAudioCaptureClient.GetNextPacketSize", hr))
				return
			}
		}
	}
}

func capturePacket(c *Capturer, lb *loopback) error {
	var data *byte
	var frames, flags uint32
	var devicePos, qpcPos uint64
	hr := comCall(lb.capture, 3, // IAudioCaptureClient::GetBuffer
		uintptr(unsafe.Pointer(&data)),
		uintptr(unsafe.Pointer(&frames)),
		uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&devicePos)),
		uintptr(unsafe.Pointer(&qpcPos)),
	)
	if failed(hr) {
		return hresult("IAudioCaptureClient.GetBuffer", hr)
	}
	if frames == 0 {
		return nil
	}

	var pcm []byte
	if flags&audclntBufferFlagsSilent != 0 || data == nil {
		pcm = lb.conv.silent(int(frames))
	} else {
		pcm = lb.conv.convert(data, int(frames))
	}
	comCall(lb.capture, 4, uintptr(frames)) // ReleaseBuffer

	if len(pcm) > 0 {
		c.emit(engine.Chunk{HostNS: c.clk.Now(), Samples: pcm})
	}
	return nil
}

func openLoopback() (*loopback, error) {
	lb := &loopback{}
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&lb.enum)),
	)
	if failed(hr) {
		lb.close()
		return nil, hresult("CoCreateInstance(MMDeviceEnumerator)", hr)
	}

	hr = comCall(lb.enum, 4, uintptr(eRender), uintptr(eConsole), uintptr(unsafe.Pointer(&lb.device)))
	if failed(hr) {
		lb.close()
		return nil, hresult("IMMDeviceEnumerator.GetDefaultAudioEndpoint", hr)
	}

	hr = comCall(lb.device, 3,
		uintptr(unsafe.Pointer(&iidIAudioClient)),
		clsctxAll,
		0,
		uintptr(unsafe.Pointer(&lb.client)),
	)
	if failed(hr) {
		lb.close()
		return nil, hresult("IMMDevice.Activate", hr)
	}

	var mix *waveFormat
	hr = comCall(lb.client, 8, uintptr(unsafe.Pointer(&mix))) // GetMixFormat
	if failed(hr) {
		lb.close()
		return nil, hresult("IAudioClient.GetMixFormat", hr)
	}
	if mix == nil {
		lb.close()
		return nil, fmt.Errorf("syscapture: the output has no mix format")
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(mix)))

	conv, err := newConverter(mix)
	if err != nil {
		lb.close()
		return nil, err
	}

	// Loopback uses the render endpoint's mix format. Let the engine pick
	// its shortest period first so the stream starts without a burst of
	// silence; some drivers only accept a nonzero duration, so retry with
	// one second.
	hr = comCall(lb.client, 3,
		uintptr(audclntShareModeShared),
		uintptr(audclntStreamFlagsLoopback),
		0,
		0,
		uintptr(unsafe.Pointer(mix)),
		0,
	)
	if failed(hr) {
		hr = comCall(lb.client, 3,
			uintptr(audclntShareModeShared),
			uintptr(audclntStreamFlagsLoopback),
			uintptr(10000000),
			0,
			uintptr(unsafe.Pointer(mix)),
			0,
		)
	}
	if failed(hr) {
		lb.close()
		return nil, hresult("IAudioClient.Initialize", hr)
	}

	hr = comCall(lb.client, 14,
		uintptr(unsafe.Pointer(&iidIAudioCaptureClient)),
		uintptr(unsafe.Pointer(&lb.capture)),
	)
	if failed(hr) {
		lb.close()
		return nil, hresult("IAudioClient.GetService", hr)
	}

	lb.conv = conv
	return lb, nil
}

// coInitialize prepares COM on the calling (locked) thread. own reports
// whether this call owns the apartment and must call CoUninitialize. A
// thread already in an STA (RPC_E_CHANGED_MODE) is usable as it is.
func coInitialize() (own bool, err error) {
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if uint32(hr) == rpcEChangedMode {
		return false, nil
	}
	if failed(hr) {
		return false, hresult("CoInitializeEx", hr)
	}
	return true, nil
}

// --- COM helpers -----------------------------------------------------------

//go:uintptrescapes
func comCall(obj uintptr, i int, args ...uintptr) uintptr {
	var a [16]uintptr
	a[0] = obj
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(method(obj, i), a[:n+1]...)
	return r
}

func method(obj uintptr, i int) uintptr {
	vtbl := *(*uintptr)(native(obj))
	return *(*uintptr)(unsafe.Add(native(vtbl), i*int(unsafe.Sizeof(uintptr(0)))))
}

func native(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

func release(obj uintptr) {
	if obj != 0 {
		comCall(obj, 2) // IUnknown::Release
	}
}

func hresult(what string, hr uintptr) error {
	return fmt.Errorf("syscapture: %s failed (HRESULT %#08x)", what, uint32(hr))
}

// --- format conversion -----------------------------------------------------

type converter struct {
	srcRate     int
	channels    int
	float       bool
	bits        int
	sampleBytes int
	blockAlign  int

	step    float64
	phase   float64
	pending []float32 // interleaved stereo at srcRate
}

func newConverter(mix *waveFormat) (*converter, error) {
	if mix.channels == 0 || mix.samplesPerSec == 0 {
		return nil, fmt.Errorf("syscapture: the output format has no channels or rate")
	}
	bits := int(mix.bitsPerSample)
	if bits != 8 && bits != 16 && bits != 24 && bits != 32 {
		return nil, fmt.Errorf("syscapture: unsupported sample width %d", bits)
	}

	isFloat := false
	switch mix.formatTag {
	case 3:
		isFloat = true
	case 1:
	case waveFormatExtensibleTag:
		if mix.cbSize < 22 {
			return nil, fmt.Errorf("syscapture: malformed WAVEFORMATEXTENSIBLE")
		}
		ext := (*waveFormatExtensible)(unsafe.Pointer(mix))
		switch {
		case ext.subFormat == ksDataFormatSubtypeFloat:
			isFloat = true
		case ext.subFormat == ksDataFormatSubtypePCM:
		default:
			return nil, fmt.Errorf("syscapture: unsupported output subformat")
		}
	default:
		return nil, fmt.Errorf("syscapture: unsupported output format %#x", mix.formatTag)
	}
	if isFloat && bits != 32 {
		return nil, fmt.Errorf("syscapture: unsupported float sample width %d", bits)
	}

	sampleBytes := bits / 8
	align := int(mix.blockAlign)
	if align < int(mix.channels)*sampleBytes {
		return nil, fmt.Errorf("syscapture: output block align %d is too small", align)
	}

	return &converter{
		srcRate:     int(mix.samplesPerSec),
		channels:    int(mix.channels),
		float:       isFloat,
		bits:        bits,
		sampleBytes: sampleBytes,
		blockAlign:  align,
		step:        float64(mix.samplesPerSec) / outputRate,
	}, nil
}

func (c *converter) convert(data *byte, frames int) []byte {
	if frames <= 0 {
		return nil
	}
	raw := unsafe.Slice(data, frames*c.blockAlign)
	if c.srcRate == outputRate {
		out := make([]int16, frames*outputChannels)
		for i := 0; i < frames; i++ {
			l, r := c.readFrame(raw[i*c.blockAlign : (i+1)*c.blockAlign])
			out[i*2] = toInt16(l)
			out[i*2+1] = toInt16(r)
		}
		return int16sToBytes(out)
	}

	for i := 0; i < frames; i++ {
		l, r := c.readFrame(raw[i*c.blockAlign : (i+1)*c.blockAlign])
		c.pending = append(c.pending, l, r)
	}
	return c.resample()
}

func (c *converter) silent(frames int) []byte {
	if frames <= 0 {
		return nil
	}
	if c.srcRate == outputRate {
		return make([]byte, frames*outputChannels*2)
	}
	for i := 0; i < frames; i++ {
		c.pending = append(c.pending, 0, 0)
	}
	return c.resample()
}

func (c *converter) readFrame(frame []byte) (float32, float32) {
	left := c.read(frame, 0)
	if c.channels == 1 {
		return left, left
	}
	return left, c.read(frame, 1)
}

func (c *converter) read(frame []byte, channel int) float32 {
	off := channel * c.sampleBytes
	switch {
	case c.float:
		return math.Float32frombits(binary.LittleEndian.Uint32(frame[off:]))
	case c.bits == 8:
		return (float32(frame[off]) - 128) / 128
	case c.bits == 16:
		return float32(int16(binary.LittleEndian.Uint16(frame[off:]))) / 32768
	case c.bits == 24:
		v := int32(frame[off]) | int32(frame[off+1])<<8 | int32(frame[off+2])<<16
		v = (v << 8) >> 8
		return float32(v) / 8388608
	case c.bits == 32:
		return float32(int32(binary.LittleEndian.Uint32(frame[off:]))) / 2147483648
	}
	return 0
}

// resample linearly from srcRate to 48000, keeping the fractional phase
// across packets.
func (c *converter) resample() []byte {
	n := len(c.pending) / 2
	out := make([]int16, 0, 64)
	for {
		i := int(c.phase)
		if i+1 >= n {
			break
		}
		frac := float32(c.phase - float64(i))
		l := c.pending[i*2]*(1-frac) + c.pending[(i+1)*2]*frac
		r := c.pending[i*2+1]*(1-frac) + c.pending[(i+1)*2+1]*frac
		out = append(out, toInt16(l), toInt16(r))
		c.phase += c.step
	}

	drop := int(c.phase)
	if drop > 0 {
		if drop >= n {
			c.pending = c.pending[:0]
			c.phase = 0
		} else {
			copy(c.pending, c.pending[drop*2:])
			c.pending = c.pending[:(n-drop)*2]
			c.phase -= float64(drop)
		}
	}
	return int16sToBytes(out)
}

func toInt16(v float32) int16 {
	if math.IsNaN(float64(v)) {
		return 0
	}
	if v > 1 {
		v = 1
	}
	if v < -1 {
		v = -1
	}
	return int16(v * 32767)
}

func int16sToBytes(s []int16) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(&s[0])), len(s)*2)
}
