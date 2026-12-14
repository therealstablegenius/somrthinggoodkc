// IPTV headend: playout, packaging (LL-HLS + LL-DASH), DVR, EPG, live events and AI hooks.
// Brand-neutral and config-driven: reuse it in any project by editing headend.json.
package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type App struct {
	cfg    *Config
	po     map[string]*Playout
	idx    map[string]*Index
	dvr    map[string]*DVR
	hub    *Hub
	epg    *EPG
	caps   *Captions
	disc   *Discover
	ledger *Ledger
	marks  *JSONL
	highs  *JSONL
	chatMu sync.Mutex
	chatAt map[string]time.Time
}

func main() {
	cfgPath := flag.String("config", "headend.json", "config file")
	flag.Parse()
	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	os.MkdirAll(cfg.DataDir, 0o755)
	a := &App{cfg: cfg, po: map[string]*Playout{}, idx: map[string]*Index{}, dvr: map[string]*DVR{}, hub: newHub(),
		caps: newCaptions(), ledger: newLedger(), chatAt: map[string]time.Time{}}
	a.disc = newDiscover(cfg, a.ledger)
	a.marks = newJSONL(cfg.DataDir + "/markers.jsonl")
	a.highs = newJSONL(cfg.DataDir + "/highlights.jsonl")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	for i := range cfg.Channels {
		ch := &cfg.Channels[i]
		p := newPlayout(cfg, ch, a.hub)
		p.disc, p.ledger = a.disc, a.ledger
		p.tele = newTelemetry(p.Degraded)
		x := newIndex(cfg, ch)
		x.caps = a.caps
		d := newDVR(cfg, ch)
		x.onDone = d.done
		a.po[ch.ID], a.idx[ch.ID], a.dvr[ch.ID] = p, x, d
		go p.Run(ctx)
		go x.Watch(done)
	}
	a.epg = newEPG(cfg, a.po, newKV(cfg))
	go a.epg.Run(done)
	go a.disc.Run(done)
	go func() {
		for range time.Tick(10 * time.Minute) {
			for _, d := range a.dvr {
				d.Prune()
			}
		}
	}()
	srv := &http.Server{Addr: cfg.Listen, Handler: a.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		close(done)
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	log.Printf("headend listening on %s with %d channel(s)", cfg.Listen, len(cfg.Channels))
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func eq(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (a *App) authed(r *http.Request, keys ...string) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	for _, k := range keys {
		if eq(tok, k) {
			return true
		}
	}
	return false
}

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	m.HandleFunc("/time", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		w.Header().Set("Cache-Control", "no-store")
		io.WriteString(w, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	})
	m.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) { cors(w); writeJSON(w, a.status()) })
	m.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		a.hub.serve(w, r, func() any { return map[string]any{"status": a.status(), "viewers": a.hub.counts()} })
	})
	m.HandleFunc("/epg", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		from := time.Now().Add(-30 * time.Minute)
		if v, err := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64); err == nil {
			from = time.Unix(v, 0)
		}
		hours := 3.0
		if v, err := strconv.ParseFloat(r.URL.Query().Get("hours"), 64); err == nil && v > 0 && v <= 48 {
			hours = v
		}
		w.Header().Set("Cache-Control", "public, max-age=30")
		writeJSON(w, a.epg.Grid(from, from.Add(time.Duration(hours*float64(time.Hour)))))
	})
	m.HandleFunc("/epg/now", func(w http.ResponseWriter, r *http.Request) { cors(w); writeJSON(w, a.epg.NowNext()) })
	m.HandleFunc("/epg/all", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AdminKey, a.cfg.AIKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		writeJSON(w, a.epg.all())
	})
	// media
	m.HandleFunc("/live/", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		if !a.originOK(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		ch, rest := split2(strings.TrimPrefix(r.URL.Path, "/live/"))
		x := a.idx[ch]
		if x == nil {
			http.NotFound(w, r)
			return
		}
		x.serve(w, r, rest)
	})
	m.HandleFunc("/dvr/", func(w http.ResponseWriter, r *http.Request) {
		if !a.originOK(r) {
			http.Error(w, "forbidden", 403)
			return
		}
		ch, rest := split2(strings.TrimPrefix(r.URL.Path, "/dvr/"))
		if d := a.dvr[ch]; d != nil {
			d.serve(w, r, rest, a.idx[ch])
			return
		}
		http.NotFound(w, r)
	})
	m.HandleFunc("/markers/", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		ch := strings.TrimPrefix(r.URL.Path, "/markers/")
		from, to, _ := window(r, a.cfg.DVRHours)
		writeJSON(w, a.marks.filter(func(v map[string]any) bool {
			s, _ := v["startMs"].(float64)
			e, _ := v["endMs"].(float64)
			return v["channel"] == ch && int64(e) >= from && int64(s) <= to
		}))
	})
	m.HandleFunc("/highlights", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		writeJSON(w, a.highs.last(50))
	})
	// moderated chat
	m.HandleFunc("/chat", a.chat)
	// AI service -> headend
	m.HandleFunc("/ai/cues", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AIKey, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		var b struct {
			Channel, Lang string
			Cues          []Cue
			Final         bool
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		if b.Final {
			a.caps.add(b.Channel, b.Lang, b.Cues)
		}
		a.hub.publish("cue", b)
		writeJSON(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("/ai/markers", a.aiAppend(a.marks, "markers"))
	m.HandleFunc("/tap/", func(w http.ResponseWriter, r *http.Request) { // live audio for ASR
		if !a.authed(r, a.cfg.AIKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		p := a.po[strings.TrimPrefix(r.URL.Path, "/tap/")]
		if p == nil {
			http.NotFound(w, r)
			return
		}
		c, done := p.Tap()
		defer done()
		w.Header().Set("Content-Type", "audio/L16; rate=16000; channels=1")
		w.Header().Set("X-Wall-Clock-Ms", strconv.FormatInt(time.Now().UnixMilli(), 10))
		fl, _ := w.(http.Flusher)
		for {
			select {
			case <-r.Context().Done():
				return
			case b := <-c:
				if _, err := w.Write(b); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		}
	})
	m.HandleFunc("/ai/epgfix", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AIKey, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		var fixes []EPGFix
		if json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&fixes) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		a.epg.applyFixes(fixes)
		for _, f := range fixes {
			a.ledger.Record(f.Ch, "epg.repair", fmt.Sprintf("%q -> %q (%s)", f.Was, f.Title, f.Category), "AI suggestion via "+f.Model)
		}
		writeJSON(w, map[string]int{"applied": len(fixes)})
	})
	m.Handle("/media/highlights/", http.StripPrefix("/media/highlights/", http.FileServer(http.Dir(a.cfg.DataDir+"/highlights"))))
	m.HandleFunc("/ai/highlights", a.aiAppend(a.highs, "highlight"))
	// admin
	m.HandleFunc("/admin/override", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		var b struct{ Channel, URL string }
		json.NewDecoder(r.Body).Decode(&b)
		p := a.po[b.Channel]
		if p == nil {
			http.Error(w, "unknown channel", 404)
			return
		}
		p.SetOverride(b.URL)
		a.ledger.Record(b.Channel, "stream.override", "emergency source set to "+redact(b.URL), "human decision")
		a.hub.publish("swap", map[string]string{"channel": b.Channel, "active": strconv.FormatBool(b.URL != "")})
		writeJSON(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("/admin/cdn", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		a.hub.publish("cdn", b)
		a.ledger.Record("all", "cdn.steer", "CDN steering changed", "human or edge decision")
		writeJSON(w, map[string]bool{"ok": true})
	})
	m.HandleFunc("/admin/discover", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		if !a.authed(r, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.Method == http.MethodPost {
			var b struct{ ID, Status, Channel, Who string }
			json.NewDecoder(r.Body).Decode(&b)
			c, err := a.disc.Decide(b.ID, b.Status, b.Channel, b.Who)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			writeJSON(w, c)
			return
		}
		if r.URL.Query().Get("run") == "1" {
			go a.disc.sweep()
		}
		writeJSON(w, a.disc.list(r.URL.Query().Get("status")))
	})
	return logReq(m)
}

func (a *App) originOK(r *http.Request) bool {
	return a.cfg.OriginKey == "" || eq(r.Header.Get("X-Origin-Key"), a.cfg.OriginKey) || eq(r.URL.Query().Get("ok"), a.cfg.OriginKey)
}

func (a *App) status() map[string]any {
	out := map[string]any{}
	for id, p := range a.po {
		out[id] = map[string]any{"status": p.status(), "health": p.tele.snapshot()}
	}
	return out
}

func (a *App) aiAppend(j *JSONL, event string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r, a.cfg.AIKey, a.cfg.AdminKey) {
			http.Error(w, "unauthorized", 401)
			return
		}
		var v map[string]any
		if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&v) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		j.append(v)
		a.hub.publish(event, v)
		writeJSON(w, map[string]bool{"ok": true})
	}
}

func (a *App) chat(w http.ResponseWriter, r *http.Request) {
	cors(w)
	if r.Method == http.MethodOptions {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	var b struct{ Ch, Name, Text string }
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&b) != nil || strings.TrimSpace(b.Text) == "" || a.po[b.Ch] == nil {
		http.Error(w, "bad message", 400)
		return
	}
	ip := r.Header.Get("CF-Connecting-IP")
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	a.chatMu.Lock()
	if time.Since(a.chatAt[ip]) < 3*time.Second {
		a.chatMu.Unlock()
		http.Error(w, "slow down", 429)
		return
	}
	a.chatAt[ip] = time.Now()
	a.chatMu.Unlock()
	b.Name, b.Text = trim(b.Name, 24), trim(b.Text, 280)
	if b.Name == "" {
		b.Name = "Viewer"
	}
	if a.cfg.ModerateURL != "" {
		body, _ := json.Marshal(map[string]string{"text": b.Name + ": " + b.Text})
		req, _ := http.NewRequest("POST", a.cfg.ModerateURL, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+a.cfg.AIKey)
		req.Header.Set("Content-Type", "application/json")
		c := http.Client{Timeout: 4 * time.Second}
		resp, err := c.Do(req)
		allowed := false // fail closed: if moderation is down, hold messages
		if err == nil {
			var v struct{ Allowed bool }
			json.NewDecoder(resp.Body).Decode(&v)
			resp.Body.Close()
			allowed = v.Allowed
		}
		if !allowed {
			a.ledger.Record(b.Ch, "chat.blocked", "message held by moderation", "automated classifier")
			http.Error(w, "message not posted", 422)
			return
		}
	}
	msg := map[string]any{"ch": b.Ch, "name": b.Name, "text": b.Text, "at": time.Now().UnixMilli()}
	a.hub.publish("chat", msg)
	writeJSON(w, msg)
}

func redact(u string) string {
	if i := strings.Index(u, "@"); i > 0 {
		if j := strings.Index(u, "://"); j > 0 && j < i {
			return u[:j+3] + "***" + u[i:]
		}
	}
	return u
}

func split2(s string) (string, string) {
	a, b, _ := strings.Cut(s, "/")
	return a, b
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func logReq(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			cors(w)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Range")
			w.WriteHeader(204)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// JSONL: tiny append-only store for markers and highlights.
type JSONL struct {
	mu   sync.Mutex
	path string
	mem  []map[string]any
}

func newJSONL(path string) *JSONL {
	j := &JSONL{path: path}
	if b, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			var v map[string]any
			if json.Unmarshal([]byte(line), &v) == nil {
				j.mem = append(j.mem, v)
			}
		}
	}
	return j
}

func (j *JSONL) append(v map[string]any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.mem = append(j.mem, v)
	if len(j.mem) > 20000 {
		j.mem = j.mem[len(j.mem)-20000:]
	}
	if f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		b, _ := json.Marshal(v)
		f.Write(append(b, '\n'))
		f.Close()
	}
}

func (j *JSONL) filter(keep func(map[string]any) bool) []map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := []map[string]any{}
	for _, v := range j.mem {
		if keep(v) {
			out = append(out, v)
		}
	}
	return out
}

func (j *JSONL) last(n int) []map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.mem) <= n {
		return append([]map[string]any(nil), j.mem...)
	}
	return append([]map[string]any(nil), j.mem[len(j.mem)-n:]...)
}
