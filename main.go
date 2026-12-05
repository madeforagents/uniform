// Uniform is a working title for a multi-device synchronized audio app.
// This build is a development harness: a real TCP transport, an NTP-style
// clock exchange and a frame-indexed jitter buffer. On macOS a Swift native
// module captures system audio and renders the stream with
// AVAudioSourceNode on the host clock; elsewhere a tone source and MyGo's
// audio monitor keep the protocol and UI testable.
package main

import (
	"log"
	"os"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	a := newApp()
	mygo.App.WhenReady(func() {
		a.localeChoice = mygo.App.ChosenLocale()
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "Uniform",
			Width:   960,
			Height:  640,
			Content: ui.View(a.view),
		})
		go a.tick()
		if os.Getenv("UNIFORM_SELFTEST") != "" {
			go a.selfTest()
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
	a.close()
}

// tick redraws the statistics while the app runs. The view itself is built
// on the main thread; this only asks the window for a new frame.
func (a *App) tick() {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		a.invalidate()
	}
}
