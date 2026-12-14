package main

// Predictive failover. Each channel's delivery health is scored every second
// (frames delivered vs expected). An EWMA baseline + z-score flags a degrading
// trend; sustained degradation moves the channel to its backup source *before*
// the feed dies outright, and the decision is written to the AXIOM0 ledger.

import (
	"math"
	"sync"
	"time"
)

type Telemetry struct {
	mu          sync.Mutex
	got, want   int
	mean, varc  float64
	n           int
	bad         int
	Score       float64 `json:"score"`  // 0..1 delivery ratio, last second
	Z           float64 `json:"z"`      // deviation from the channel's own baseline
	Degrading   bool    `json:"degrading"`
	onDegrade   func(reason string)
	lastTrigger time.Time
}

func newTelemetry(onDegrade func(string)) *Telemetry {
	t := &Telemetry{onDegrade: onDegrade}
	go t.loop()
	return t
}

func (t *Telemetry) tick(fresh bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.want++
	if fresh {
		t.got++
	}
	t.mu.Unlock()
}

func (t *Telemetry) loop() {
	for range time.Tick(time.Second) {
		t.mu.Lock()
		if t.want == 0 {
			t.mu.Unlock()
			continue
		}
		x := float64(t.got) / float64(t.want)
		t.got, t.want = 0, 0
		t.n++
		const a = 0.05
		if t.n == 1 {
			t.mean = x
		}
		d := x - t.mean
		sd := math.Sqrt(t.varc)
		z := 0.0
		if sd > 0.01 {
			z = d / sd
		} else if d < -0.05 {
			z = -6
		}
		t.mean += a * d
		t.varc = (1 - a) * (t.varc + a*d*d)
		t.Score, t.Z = x, z
		// degrading: well below baseline, or delivery under 85%, for 3 seconds running
		if z < -3 || x < 0.85 {
			t.bad++
		} else if t.bad > 0 {
			t.bad--
		}
		trigger := t.bad >= 3 && time.Since(t.lastTrigger) > 60*time.Second && t.n > 10
		t.Degrading = t.bad >= 3
		if trigger {
			t.lastTrigger = time.Now()
			t.bad = 0
		}
		t.mu.Unlock()
		if trigger && t.onDegrade != nil {
			t.onDegrade("delivery degrading (ratio < 85% or z < -3 for 3 s)")
		}
	}
}

func (t *Telemetry) snapshot() map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return map[string]any{"score": t.Score, "z": math.Round(t.Z*100) / 100, "degrading": t.Degrading}
}
