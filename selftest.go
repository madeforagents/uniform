package main

import (
	"fmt"
	"log"
	"time"
)

// selfTest runs the whole client pipeline inside the app: a tone host, a
// client on loopback, and the native player. It exists because Go tests do
// not run on iOS; set UNIFORM_SELFTEST=1 to run it on a simulator or device.
// The result is printed as "UNIFORM SELFTEST OK" or "UNIFORM SELFTEST FAIL".
func (a *App) selfTest() {
	fail := func(format string, args ...any) {
		log.Printf("UNIFORM SELFTEST FAIL: "+format, args...)
	}
	okStep := func(what string, timeout time.Duration, cond func() bool) bool {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if cond() {
				log.Printf("UNIFORM SELFTEST step ok: %s", what)
				return true
			}
			time.Sleep(50 * time.Millisecond)
		}
		fail("timed out waiting for %s", what)
		return false
	}

	a.mu.Lock()
	a.hostAddr = "127.0.0.1:0"
	a.captureOn = false
	a.monitorOn = true
	a.volume = 0.05
	a.mu.Unlock()

	a.startHost()
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv == nil {
		fail("host did not start: %s", a.snapshot().hostErr)
		return
	}
	a.mu.Lock()
	a.clientAddr = srv.Addr()
	a.mu.Unlock()
	a.connectClient()

	if !okStep("clock sync", 10*time.Second, func() bool {
		s := a.snapshot()
		return s.clientActive && s.client.Synced && s.client.Samples >= 4
	}) {
		return
	}

	a.startSession()
	if !okStep("native player", 10*time.Second, func() bool {
		s := a.snapshot()
		return s.nativeOut && s.client.Started
	}) {
		return
	}
	if !okStep("rendered frames", 10*time.Second, func() bool {
		s := a.snapshot()
		return s.playerStats.RenderFrame > 0
	}) {
		return
	}

	// Let playback run through a few chunks, then report what the audio
	// engine and the session actually did.
	time.Sleep(2 * time.Second)
	s := a.snapshot()
	if s.playerStats.BufferedFrames <= 0 {
		fail("native ring is empty: %+v", s.playerStats)
		return
	}
	if s.playerStats.Underruns > 5 {
		fail("too many native underruns: %+v", s.playerStats)
		return
	}
	log.Printf("UNIFORM SELFTEST stats: offset=%.3fms rtt=%.3fms buffer=%d frames render=%d underruns=%d route=%s (%s, %.1fms, bluetooth=%v)",
		s.client.OffsetMS,
		s.client.RTTMS,
		s.playerStats.BufferedFrames,
		s.playerStats.RenderFrame,
		s.playerStats.Underruns,
		s.playerStats.OutputName,
		s.playerStats.OutputType,
		s.playerStats.OutputLatencyMS,
		s.playerStats.Bluetooth,
	)

	// Keep playing for a while; background the app during this window to
	// check that the audio session survives leaving the foreground.
	first := s.playerStats.RenderFrame
	start := time.Now()
	for i := 0; i < 8; i++ {
		time.Sleep(time.Second)
		tick := a.snapshot()
		log.Printf("UNIFORM SELFTEST tick %d: render=%d buffered=%d underruns=%d",
			i+1, tick.playerStats.RenderFrame, tick.playerStats.BufferedFrames, tick.playerStats.Underruns)
	}
	final := a.snapshot()
	advanced := final.playerStats.RenderFrame - first
	elapsed := time.Since(start)
	want := int64(elapsed.Seconds() * 48000 * 0.8)
	if advanced < want {
		fail("render advanced %d frames in %s, want at least %d (background audio stopped?)", advanced, elapsed.Round(time.Millisecond), want)
		return
	}
	if final.playerStats.Underruns > 10 {
		fail("too many underruns after backgrounding: %+v", final.playerStats)
		return
	}
	fmt.Println("UNIFORM SELFTEST OK")
}
