package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestViewRenders(t *testing.T) {
	a := newApp()
	a.monitorOn = false
	tt := ui.NewTester(a.view, 960, 640)
	for _, want := range []string{"Uniform", "Start host", "Connect", "Play on this PC"} {
		if !tt.HasText(want) {
			t.Errorf("view lacks %q; texts: %q", want, tt.Texts())
		}
	}
}

func TestStartAndStopHostFromView(t *testing.T) {
	a := newApp()
	a.hostAddr = "127.0.0.1:0"
	a.monitorOn = false
	t.Cleanup(a.close)

	tt := ui.NewTester(a.view, 960, 640)
	if err := tt.Click("Start host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Stop host") {
		t.Fatalf("host did not start; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started := a.srv != nil
	a.mu.Unlock()
	if !started {
		t.Fatal("server is nil after Start host")
	}

	if err := tt.Click("Stop host"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Start host") {
		t.Fatalf("host did not stop; texts: %q", tt.Texts())
	}
	a.mu.Lock()
	started = a.srv != nil
	a.mu.Unlock()
	if started {
		t.Fatal("server is not nil after Stop host")
	}
}
