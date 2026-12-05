package clocksync

import (
	"testing"
	"time"
)

const ms = int64(time.Millisecond)

func TestEstimateSymmetric(t *testing.T) {
	const offset = 5 * int64(time.Second)
	const up = 2 * ms
	const down = 2 * ms
	s := New(8)
	t0 := 1000 * ms
	t1 := t0 + offset + up
	t2 := t1 + 1*ms
	t3 := t2 - offset + down
	s.Add(t0, t1, t2, t3)

	got, rtt, ok := s.Estimate()
	if !ok {
		t.Fatal("no estimate")
	}
	if got != offset {
		t.Fatalf("offset = %d, want %d", got, offset)
	}
	if rtt != up+down {
		t.Fatalf("rtt = %d, want %d", rtt, up+down)
	}
}

func TestEstimateRejectsAsymmetricHighRTT(t *testing.T) {
	s := New(32)
	const offset = 2 * int64(time.Second)

	// The best path is symmetric and precise.
	t0 := 10 * ms
	t1 := t0 + offset + 1*ms
	t2 := t1
	t3 := t2 - offset + 1*ms
	s.Add(t0, t1, t2, t3)

	// A congested path is asymmetric: its offset is wrong by 10 ms.
	for i := 0; i < 20; i++ {
		t0 = int64(100+i*10) * ms
		t1 = t0 + offset + 20*ms
		t2 = t1
		t3 = t2 - offset + 40*ms
		s.Add(t0, t1, t2, t3)
	}

	got, _, ok := s.Estimate()
	if !ok {
		t.Fatal("no estimate")
	}
	if d := got - offset; d < -ms || d > ms {
		t.Fatalf("offset error = %d ns, want within 1 ms", d)
	}
}

func TestEstimateMedian(t *testing.T) {
	s := New(64)
	const offset = 7 * int64(time.Second)
	for i := int64(0); i < 21; i++ {
		t0 := i * 100 * ms
		t1 := t0 + offset + 2*ms
		t2 := t1
		t3 := t2 - offset + 2*ms
		// A few outliers.
		if i%10 == 0 {
			t1 += 5 * ms
		}
		s.Add(t0, t1, t2, t3)
	}
	got, _, _ := s.Estimate()
	if d := got - offset; d < -ms || d > ms {
		t.Fatalf("offset error = %d ns, want within 1 ms", d)
	}
}

func TestConversions(t *testing.T) {
	s := New(8)
	const offset = 3 * int64(time.Second)
	t0 := 100 * ms
	t1 := t0 + offset + ms
	t2 := t1
	t3 := t2 - offset + ms
	s.Add(t0, t1, t2, t3)

	server, ok := s.ServerTime(t0)
	if !ok || server != t0+offset {
		t.Fatalf("ServerTime = %d, %v; want %d", server, ok, t0+offset)
	}
	client, ok := s.ClientTime(t0 + offset)
	if !ok || client != t0 {
		t.Fatalf("ClientTime = %d, %v; want %d", client, ok, t0)
	}
}

func TestEmpty(t *testing.T) {
	s := New(8)
	if _, _, ok := s.Estimate(); ok {
		t.Fatal("empty syncer has an estimate")
	}
}
