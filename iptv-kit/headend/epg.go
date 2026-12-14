package main

// EPG engine. Builds the guide from (1) the headend's own channels (loop schedules
// and live slots) and (2) XMLTV feeds, enriches artwork from TMDB, stores programmes
// in Postgres, and publishes small "now/next" and 24 h grid payloads to Redis/Upstash
// so the edge answers guide requests without parsing anything.

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	_ "github.com/lib/pq"
)

type Programme struct {
	Ch       string    `json:"ch"`
	Start    time.Time `json:"start"`
	Stop     time.Time `json:"stop"`
	Title    string    `json:"title"`
	Desc     string    `json:"desc,omitempty"`
	Img      string    `json:"img,omitempty"`
	Category string    `json:"cat,omitempty"`
	Source   string    `json:"src,omitempty"`
	License  string    `json:"lic,omitempty"`
}

type EPGFix struct {
	Ch       string `json:"ch"`
	Start    int64  `json:"start"` // unix seconds
	Was      string `json:"was"`
	Title    string `json:"title"`
	Category string `json:"category"`
	Desc     string `json:"desc"`
	Model    string `json:"model"`
}

type EPG struct {
	fixes map[string]EPGFix
	cfg   *Config
	po    map[string]*Playout
	kv    *KV
	db    *sql.DB
	mu    sync.RWMutex
	progs []Programme
	ext   []Programme // from XMLTV
	art   map[string]string
	loc   *time.Location
}

func newEPG(cfg *Config, po map[string]*Playout, kv *KV) *EPG {
	e := &EPG{cfg: cfg, po: po, kv: kv, art: map[string]string{}, fixes: map[string]EPGFix{}}
	e.loc, _ = time.LoadLocation(cfg.Timezone)
	if e.loc == nil {
		e.loc = time.UTC
	}
	if cfg.Postgres != "" {
		db, err := sql.Open("postgres", cfg.Postgres)
		if err == nil {
			_, err = db.Exec(`CREATE TABLE IF NOT EXISTS epg_programmes (
				channel text NOT NULL, start timestamptz NOT NULL, stop timestamptz NOT NULL,
				title text NOT NULL, descr text, img text, category text, source text, license text,
				PRIMARY KEY (channel, start))`)
		}
		if err != nil {
			log.Printf("[epg] postgres unavailable: %v", err)
		} else {
			e.db = db
		}
	}
	return e
}

func (e *EPG) Run(stop <-chan struct{}) {
	e.fetchXMLTV()
	e.build()
	lastX := time.Now()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			e.mu.RLock()
			empty := len(e.ext) == 0 && len(e.cfg.EPG.XMLTV) > 0
			e.mu.RUnlock()
			if h := e.cfg.EPG.RefreshHours; empty || h > 0 && time.Since(lastX) > time.Duration(h*float64(time.Hour)) {
				e.fetchXMLTV()
				lastX = time.Now()
			}
			e.build()
		}
	}
}

func (e *EPG) build() {
	from, to := time.Now().Add(-6*time.Hour), time.Now().Add(48*time.Hour)
	var all []Programme
	for _, ch := range e.cfg.Channels {
		switch ch.Type {
		case "loop":
			all = append(all, e.loopSchedule(&ch, from, to)...)
		case "live":
			all = append(all, e.liveSchedule(&ch, from, to)...)
		}
	}
	e.mu.RLock()
	all = append(all, e.ext...)
	e.mu.RUnlock()
	sort.Slice(all, func(i, j int) bool {
		if all[i].Ch != all[j].Ch {
			return all[i].Ch < all[j].Ch
		}
		return all[i].Start.Before(all[j].Start)
	})
	e.mu.RLock()
	for i := range all {
		if f, ok := e.fixes[fmt.Sprintf("%s|%d", all[i].Ch, all[i].Start.Unix())]; ok {
			all[i].Title = f.Title
			if f.Category != "" {
				all[i].Category = f.Category
			}
			if f.Desc != "" && all[i].Desc == "" {
				all[i].Desc = f.Desc
			}
		}
	}
	e.mu.RUnlock()
	e.enrich(all)
	e.mu.Lock()
	e.progs = all
	e.mu.Unlock()
	e.store(all)
	e.publish()
}

func (e *EPG) loopSchedule(ch *Channel, from, to time.Time) []Programme {
	p := e.po[ch.ID]
	if p == nil {
		return nil
	}
	items := p.loadItems()
	if len(items) == 0 {
		return nil
	}
	i, off := loopPosition(items, p.epoch(), from)
	t := from.Add(-time.Duration(off * float64(time.Second)))
	var out []Programme
	for t.Before(to) && len(out) < 2000 {
		it := items[i]
		end := t.Add(time.Duration(it.Dur * float64(time.Second)))
		desc := it.Desc
		if it.License != "" && it.License != "owned" {
			desc = strings.TrimSpace(desc + " · " + it.License + attribution(it))
		}
		out = append(out, Programme{Ch: ch.ID, Start: t, Stop: end, Title: it.Title, Desc: desc, License: it.License, Source: "schedule"})
		t, i = end, (i+1)%len(items)
	}
	return out
}

func attribution(it Item) string {
	if it.SourceURL != "" {
		return " · Source: " + it.SourceURL
	}
	return ""
}

var dayIdx = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func dayMatch(spec string, d time.Weekday) bool {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "" || spec == "daily" {
		return true
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if a, b, ok := strings.Cut(part, "-"); ok {
			s, e := dayIdx[a[:min(3, len(a))]], dayIdx[b[:min(3, len(b))]]
			for x := s; ; x = (x + 1) % 7 {
				if x == int(d) {
					return true
				}
				if x == e {
					break
				}
			}
		} else if len(part) >= 3 && dayIdx[part[:3]] == int(d) {
			return true
		}
	}
	return false
}

func (e *EPG) liveSchedule(ch *Channel, from, to time.Time) []Programme {
	var slots []Programme
	for d := from.In(e.loc).Truncate(24 * time.Hour).Add(-24 * time.Hour); d.Before(to); d = d.Add(24 * time.Hour) {
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, e.loc)
		for _, s := range ch.Schedule {
			if !dayMatch(s.Days, day.Weekday()) {
				continue
			}
			st, err1 := time.ParseInLocation("15:04", s.Start, e.loc)
			en, err2 := time.ParseInLocation("15:04", s.End, e.loc)
			if err1 != nil || err2 != nil {
				continue
			}
			a := day.Add(time.Duration(st.Hour())*time.Hour + time.Duration(st.Minute())*time.Minute)
			b := day.Add(time.Duration(en.Hour())*time.Hour + time.Duration(en.Minute())*time.Minute)
			if !b.After(a) {
				b = b.Add(24 * time.Hour)
			}
			if b.After(from) && a.Before(to) {
				slots = append(slots, Programme{Ch: ch.ID, Start: a, Stop: b, Title: s.Title, Desc: s.Desc, Source: "schedule", Category: "Live"})
			}
		}
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].Start.Before(slots[j].Start) })
	// fill the gaps so the guide never shows holes
	var out []Programme
	t := from.Truncate(time.Hour)
	gap := ch.Name
	if ch.Backup != "" {
		gap = ch.Name + " · Around the clock"
	}
	for _, s := range slots {
		if s.Start.After(t) {
			out = append(out, Programme{Ch: ch.ID, Start: t, Stop: s.Start, Title: gap, Source: "schedule"})
		}
		if s.Stop.After(t) {
			out = append(out, s)
			t = s.Stop
		}
	}
	if t.Before(to) {
		out = append(out, Programme{Ch: ch.ID, Start: t, Stop: to, Title: gap, Source: "schedule"})
	}
	return out
}

// ---------- XMLTV ----------

type xmlProg struct {
	Start   string `xml:"start,attr"`
	Stop    string `xml:"stop,attr"`
	Channel string `xml:"channel,attr"`
	Title   []struct{ V string `xml:",chardata"` } `xml:"title"`
	Desc    []struct{ V string `xml:",chardata"` } `xml:"desc"`
	Cat     []struct{ V string `xml:",chardata"` } `xml:"category"`
	Icon    []struct{ Src string `xml:"src,attr"` } `xml:"icon"`
}

func parseXMLTVTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if len(s) >= 14 {
		layout := "20060102150405"
		if len(s) > 15 && (s[15] == '+' || s[15] == '-') {
			return time.Parse(layout+" -0700", s[:20])
		}
		return time.Parse(layout, s[:14])
	}
	return time.Time{}, fmt.Errorf("bad xmltv time %q", s)
}

func (e *EPG) fetchXMLTV() {
	var out []Programme
	horizon := time.Now().Add(48 * time.Hour)
	for _, src := range e.cfg.EPG.XMLTV {
		resp, err := http.Get(src.URL)
		if err != nil {
			log.Printf("[epg] xmltv %s: %v", src.URL, err)
			continue
		}
		var r io.Reader = resp.Body
		if strings.HasSuffix(src.URL, ".gz") || resp.Header.Get("Content-Type") == "application/gzip" {
			if gz, err := gzip.NewReader(resp.Body); err == nil {
				r = gz
			}
		}
		dec := xml.NewDecoder(r)
		dec.Strict = false
		n := 0
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			se, ok := tok.(xml.StartElement)
			if !ok || se.Name.Local != "programme" {
				continue
			}
			var p xmlProg
			if dec.DecodeElement(&p, &se) != nil {
				continue
			}
			ch := src.Map[p.Channel]
			if ch == "" {
				continue // normalize: only mapped channel ids are kept
			}
			st, err1 := parseXMLTVTime(p.Start)
			en, err2 := parseXMLTVTime(p.Stop)
			if err1 != nil || err2 != nil || en.Before(time.Now().Add(-6*time.Hour)) || st.After(horizon) {
				continue
			}
			pr := Programme{Ch: ch, Start: st, Stop: en, Source: "xmltv"}
			if len(p.Title) > 0 {
				pr.Title = strings.TrimSpace(p.Title[0].V)
			}
			if len(p.Desc) > 0 {
				pr.Desc = strings.TrimSpace(p.Desc[0].V)
			}
			if len(p.Cat) > 0 {
				pr.Category = strings.TrimSpace(p.Cat[0].V)
			}
			if len(p.Icon) > 0 {
				pr.Img = p.Icon[0].Src
			}
			out = append(out, pr)
			n++
		}
		resp.Body.Close()
		log.Printf("[epg] xmltv %s: %d programmes", src.URL, n)
	}
	e.mu.Lock()
	e.ext = out
	e.mu.Unlock()
}

// ---------- enrichment ----------

func (e *EPG) enrich(ps []Programme) {
	key := e.cfg.EPG.TMDBKey
	lookups := 0
	for i := range ps {
		if ps[i].Img != "" || ps[i].Title == "" {
			continue
		}
		e.mu.RLock()
		img, seen := e.art[ps[i].Title]
		e.mu.RUnlock()
		if !seen && key != "" && lookups < 20 {
			lookups++
			img = tmdbPoster(key, ps[i].Title)
			e.mu.Lock()
			e.art[ps[i].Title] = img
			e.mu.Unlock()
		}
		ps[i].Img = img
	}
}

func tmdbPoster(key, title string) string {
	u := "https://api.themoviedb.org/3/search/multi?api_key=" + url.QueryEscape(key) + "&query=" + url.QueryEscape(title)
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var r struct {
		Results []struct{ Poster string `json:"poster_path"` } `json:"results"`
	}
	json.NewDecoder(resp.Body).Decode(&r)
	for _, x := range r.Results {
		if x.Poster != "" {
			return "https://image.tmdb.org/t/p/w342" + x.Poster
		}
	}
	return ""
}

// ---------- storage + publishing ----------

func (e *EPG) store(ps []Programme) {
	if e.db == nil {
		return
	}
	tx, err := e.db.Begin()
	if err != nil {
		return
	}
	st, _ := tx.Prepare(`INSERT INTO epg_programmes (channel,start,stop,title,descr,img,category,source,license)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (channel,start) DO UPDATE SET stop=$3,title=$4,descr=$5,img=$6,category=$7,source=$8,license=$9`)
	for _, p := range ps {
		st.Exec(p.Ch, p.Start, p.Stop, p.Title, p.Desc, p.Img, p.Category, p.Source, p.License)
	}
	tx.Exec(`DELETE FROM epg_programmes WHERE stop < now() - interval '2 days'`)
	tx.Commit()
}

// Grid is the compact payload the edge slices per request.
func (e *EPG) Grid(from, to time.Time) map[string]any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	chans := []map[string]any{}
	for _, c := range e.cfg.Channels {
		chans = append(chans, map[string]any{"id": c.ID, "number": c.Number, "name": c.Name, "logo": c.Logo})
	}
	progs := map[string][][]any{}
	for _, p := range e.progs {
		if p.Stop.After(from) && p.Start.Before(to) {
			progs[p.Ch] = append(progs[p.Ch], []any{p.Start.Unix(), p.Stop.Unix(), p.Title, p.Img, p.Desc, p.Category})
		}
	}
	return map[string]any{"generated": time.Now().Unix(), "channels": chans, "programmes": progs}
}

func (e *EPG) NowNext() map[string]any {
	e.mu.RLock()
	defer e.mu.RUnlock()
	now := time.Now()
	out := map[string]any{}
	for _, c := range e.cfg.Channels {
		var cur, next *Programme
		for i := range e.progs {
			p := &e.progs[i]
			if p.Ch != c.ID {
				continue
			}
			if !p.Start.After(now) && p.Stop.After(now) {
				cur = p
			} else if p.Start.After(now) && (next == nil || p.Start.Before(next.Start)) {
				next = p
			}
		}
		out[c.ID] = map[string]any{"now": cur, "next": next}
	}
	return out
}

func (e *EPG) publish() {
	if e.kv == nil {
		return
	}
	g, _ := json.Marshal(e.Grid(time.Now().Add(-2*time.Hour), time.Now().Add(26*time.Hour)))
	nn, _ := json.Marshal(e.NowNext())
	if err := e.kv.Set("epg:grid", string(g), 2*time.Hour); err != nil {
		log.Printf("[epg] publish: %v", err)
	}
	e.kv.Set("epg:nownext", string(nn), 2*time.Hour)
}

func (e *EPG) applyFixes(fs []EPGFix) {
	e.mu.Lock()
	for _, f := range fs {
		if f.Title != "" {
			e.fixes[fmt.Sprintf("%s|%d", f.Ch, f.Start)] = f
		}
	}
	e.mu.Unlock()
	go e.build()
}

// Search: plain substring fallback (semantic search lives in the AI service).
func (e *EPG) all() []Programme {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]Programme(nil), e.progs...)
}
