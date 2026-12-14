package main

// Server-Sent Events hub: channel status, emergency swaps, CDN steering, captions,
// moderated chat and live viewer counts — no page reloads.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

type sub struct {
	ch  string
	out chan []byte
}

type Hub struct {
	mu   sync.Mutex
	subs map[*sub]bool
}

func newHub() *Hub {
	h := &Hub{subs: map[*sub]bool{}}
	go func() {
		for range time.Tick(10 * time.Second) {
			h.publish("viewers", h.counts())
		}
	}()
	return h
}

func (h *Hub) counts() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := map[string]int{}
	for s := range h.subs {
		if s.ch != "" {
			c[s.ch]++
		}
	}
	return c
}

func (h *Hub) publish(event string, data any) {
	b, _ := json.Marshal(data)
	msg := []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.out <- msg:
		default: // slow client: drop rather than block everyone
		}
	}
}

func (h *Hub) serve(w http.ResponseWriter, r *http.Request, initial func() any) {
	cors(w)
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	s := &sub{ch: r.URL.Query().Get("ch"), out: make(chan []byte, 64)}
	h.mu.Lock()
	h.subs[s] = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.subs, s); h.mu.Unlock() }()
	b, _ := json.Marshal(initial())
	fmt.Fprintf(w, "retry: 3000\nevent: hello\ndata: %s\n\n", b)
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-s.out:
			w.Write(m)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}
