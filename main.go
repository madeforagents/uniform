// Uniform is a working title for a multi-device synchronized audio app.
// This Windows build is a development harness: a real TCP transport, an
// NTP-style clock exchange, a frame-indexed jitter buffer, and a tone
// source, so the protocol and UI can be developed before the macOS/iOS
// audio engines exist.
package main

import (
	"log"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func main() {
	a := newApp()
	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:   "Uniform",
			Width:   960,
			Height:  640,
			Content: ui.View(a.view),
		})
		go a.tick()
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
