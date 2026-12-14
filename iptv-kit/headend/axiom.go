package main

// AXIOM0 ledger client: automated decisions are recorded as signed, hash-chained
// occurrences in AXIOM0 (POST /v1/occurrences), so every failover, approval and
// moderation action has an accountable trail. Optional: set AXIOM0_URL + AXIOM0_API_KEY.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

type Ledger struct{ url, key string }

func newLedger() *Ledger {
	return &Ledger{strings.TrimRight(os.Getenv("AXIOM0_URL"), "/"), os.Getenv("AXIOM0_API_KEY")}
}

func (l *Ledger) Record(channel, category, summary, confidence string) {
	if l == nil || l.url == "" {
		log.Printf("[ledger] %s %s: %s", channel, category, summary)
		return
	}
	now := time.Now().UTC()
	body, _ := json.Marshal(map[string]string{
		"external_id": fmt.Sprintf("iptv-%s-%s-%d", channel, category, now.UnixNano()),
		"event_at": now.Format(time.RFC3339), "area": "iptv:" + channel, "category": category,
		"summary": summary, "source_label": "iptv-headend", "source_url": "local://headend/" + channel,
		"confidence_note": confidence,
	})
	go func() {
		req, _ := http.NewRequest("POST", l.url+"/v1/occurrences", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Axiom0-Key", l.key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Printf("[ledger] %v", err)
			return
		}
		resp.Body.Close()
	}()
}
