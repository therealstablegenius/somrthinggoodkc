package main

// Content discovery ("TV worker"): searches sources whose licenses allow rebroadcast,
// queues candidates for human approval, and only approved items go on air.
//  - Internet Archive: public domain / CC0 / CC BY / CC BY-SA videos (playable on headend loop channels)
//  - YouTube Data API: Creative Commons + embeddable videos (for a YouTube-rotation channel; embed only)
// Non-commercial (NC) and no-derivatives (ND) licenses are skipped: a branded channel is
// commercial use, and the headend adds a logo.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Candidate struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"` // archive | youtube
	Title     string  `json:"title"`
	Desc      string  `json:"desc,omitempty"`
	Src       string  `json:"src"` // playable file URL (archive) or YouTube video id
	License   string  `json:"license"`
	SourceURL string  `json:"sourceUrl"`
	Thumb     string  `json:"thumb,omitempty"`
	Dur       float64 `json:"dur"`
	Status    string  `json:"status"` // pending | approved | rejected
	Channel   string  `json:"channel,omitempty"`
	Found     string  `json:"found"`
}

type Discover struct {
	cfg    *Config
	path   string
	mu     sync.Mutex
	items  map[string]*Candidate
	ledger *Ledger
	topics []string
	ytKey  string
}

func newDiscover(cfg *Config, ledger *Ledger) *Discover {
	d := &Discover{cfg: cfg, path: filepath.Join(cfg.DataDir, "discover.json"), items: map[string]*Candidate{}, ledger: ledger,
		topics: cfg.Discover.Topics, ytKey: envv(cfg.Discover.YouTubeKey)}
	if len(d.topics) == 0 {
		d.topics = []string{"cooking", "recipe", "cookery", "soul food", "barbecue", "baking"}
	}
	if b, err := os.ReadFile(d.path); err == nil {
		var list []*Candidate
		json.Unmarshal(b, &list)
		for _, c := range list {
			d.items[c.ID] = c
		}
	}
	return d
}

func (d *Discover) save() {
	list := make([]*Candidate, 0, len(d.items))
	for _, c := range d.items {
		list = append(list, c)
	}
	b, _ := json.MarshalIndent(list, "", " ")
	os.WriteFile(d.path+".tmp", b, 0o644)
	os.Rename(d.path+".tmp", d.path)
}

func (d *Discover) Run(stop <-chan struct{}) {
	if !d.cfg.Discover.Enabled {
		return
	}
	every := time.Duration(d.cfg.Discover.EveryHours * float64(time.Hour))
	if every <= 0 {
		every = 12 * time.Hour
	}
	for {
		d.sweep()
		select {
		case <-stop:
			return
		case <-time.After(every):
		}
	}
}

func (d *Discover) sweep() {
	n := 0
	for _, c := range d.archive() {
		n += d.add(c)
	}
	if d.ytKey != "" {
		for _, c := range d.youtube() {
			n += d.add(c)
		}
	}
	log.Printf("[discover] %d new candidates waiting for approval", n)
}

func (d *Discover) add(c *Candidate) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.items[c.ID]; ok {
		return 0
	}
	c.Status, c.Found = "pending", time.Now().UTC().Format(time.RFC3339)
	d.items[c.ID] = c
	d.save()
	return 1
}

var badLicense = regexp.MustCompile(`(?i)(-nc|-nd|/nc|/nd|noncommercial|noderiv)`)

func licenseName(u string) string {
	l := strings.ToLower(u)
	switch {
	case strings.Contains(l, "publicdomain/zero"):
		return "CC0 1.0 (public domain dedication)"
	case strings.Contains(l, "publicdomain/mark"):
		return "Public Domain Mark"
	case strings.Contains(l, "/by-sa/"):
		return "CC BY-SA (" + u + ")"
	case strings.Contains(l, "/by/"):
		return "CC BY (" + u + ")"
	}
	return ""
}

func getJSON(u string, v any) error {
	c := http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (d *Discover) archive() []*Candidate {
	terms := make([]string, len(d.topics))
	for i, t := range d.topics {
		terms[i] = strconv.Quote(t)
	}
	q := fmt.Sprintf("(title:(%s) OR subject:(%s)) AND mediatype:movies AND (licenseurl:*creativecommons.org* OR licenseurl:*publicdomain*)",
		strings.Join(terms, " OR "), strings.Join(terms, " OR "))
	u := "https://archive.org/advancedsearch.php?q=" + url.QueryEscape(q) +
		"&fl[]=identifier&fl[]=title&fl[]=description&fl[]=licenseurl&sort[]=downloads+desc&rows=40&output=json"
	var r struct {
		Response struct {
			Docs []struct {
				ID      string `json:"identifier"`
				Title   any    `json:"title"`
				Desc    any    `json:"description"`
				License string `json:"licenseurl"`
			} `json:"docs"`
		} `json:"response"`
	}
	if err := getJSON(u, &r); err != nil {
		log.Printf("[discover] archive search: %v", err)
		return nil
	}
	var out []*Candidate
	for _, doc := range r.Response.Docs {
		lic := licenseName(doc.License)
		if lic == "" || badLicense.MatchString(doc.License) {
			continue
		}
		d.mu.Lock()
		_, seen := d.items["ia:"+doc.ID]
		d.mu.Unlock()
		if seen {
			continue
		}
		var meta struct {
			Files []struct {
				Name, Format, Length string
			} `json:"files"`
		}
		if getJSON("https://archive.org/metadata/"+url.PathEscape(doc.ID), &meta) != nil {
			continue
		}
		best, dur := "", 0.0
		for _, f := range meta.Files {
			fl := strings.ToLower(f.Format)
			if strings.HasSuffix(strings.ToLower(f.Name), ".mp4") && (strings.Contains(fl, "h.264") || strings.Contains(fl, "mpeg4")) {
				if best == "" || strings.Contains(fl, "h.264") {
					best, dur = f.Name, parseLength(f.Length)
				}
			}
		}
		if best == "" {
			continue
		}
		out = append(out, &Candidate{ID: "ia:" + doc.ID, Kind: "archive", Title: str(doc.Title), Desc: trim(str(doc.Desc), 300),
			Src: "https://archive.org/download/" + url.PathEscape(doc.ID) + "/" + url.PathEscape(best), License: lic,
			SourceURL: "https://archive.org/details/" + doc.ID, Thumb: "https://archive.org/services/img/" + doc.ID, Dur: dur})
	}
	return out
}

func (d *Discover) youtube() []*Candidate {
	var out []*Candidate
	for _, t := range d.topics {
		u := "https://www.googleapis.com/youtube/v3/search?part=snippet&type=video&videoLicense=creativeCommon&videoEmbeddable=true&videoSyndicated=true&maxResults=15&q=" +
			url.QueryEscape(t) + "&key=" + url.QueryEscape(d.ytKey)
		var r struct {
			Items []struct {
				ID      struct{ VideoID string `json:"videoId"` } `json:"id"`
				Snippet struct {
					Title, Description, ChannelTitle string
					Thumbnails                       struct{ High struct{ URL string } } `json:"thumbnails"`
				} `json:"snippet"`
			} `json:"items"`
		}
		if err := getJSON(u, &r); err != nil {
			log.Printf("[discover] youtube: %v", err)
			return out
		}
		var ids []string
		for _, it := range r.Items {
			ids = append(ids, it.ID.VideoID)
			out = append(out, &Candidate{ID: "yt:" + it.ID.VideoID, Kind: "youtube", Title: it.Snippet.Title,
				Desc: trim(it.Snippet.Description, 300) + " · by " + it.Snippet.ChannelTitle, Src: it.ID.VideoID,
				License: "CC BY (YouTube Creative Commons)", SourceURL: "https://www.youtube.com/watch?v=" + it.ID.VideoID,
				Thumb: it.Snippet.Thumbnails.High.URL})
		}
		// durations
		var v struct {
			Items []struct {
				ID             string
				ContentDetails struct{ Duration string } `json:"contentDetails"`
			} `json:"items"`
		}
		if getJSON("https://www.googleapis.com/youtube/v3/videos?part=contentDetails&id="+strings.Join(ids, ",")+"&key="+url.QueryEscape(d.ytKey), &v) == nil {
			for _, it := range v.Items {
				for _, c := range out {
					if c.Src == it.ID {
						c.Dur = isoDur(it.ContentDetails.Duration)
					}
				}
			}
		}
	}
	return out
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) > 0 {
			return str(x[0])
		}
	}
	return ""
}

func trim(s string, n int) string {
	s = strings.Join(strings.Fields(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(s, " ")), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func parseLength(s string) float64 {
	if strings.Contains(s, ":") {
		var t float64
		for _, p := range strings.Split(s, ":") {
			v, _ := strconv.ParseFloat(p, 64)
			t = t*60 + v
		}
		return t
	}
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

var isoRe = regexp.MustCompile(`PT(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?`)

func isoDur(s string) float64 {
	m := isoRe.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	se, _ := strconv.Atoi(m[3])
	return float64(h*3600 + mi*60 + se)
}

// Decide approves or rejects a candidate; approved archive items join a loop channel.
func (d *Discover) Decide(id, status, channel, who string) (*Candidate, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.items[id]
	if c == nil {
		return nil, fmt.Errorf("unknown candidate")
	}
	if status != "approved" && status != "rejected" {
		return nil, fmt.Errorf("status must be approved or rejected")
	}
	c.Status, c.Channel = status, channel
	d.save()
	d.ledger.Record(channel, "content."+status, fmt.Sprintf("%s %s %q (%s) by %s", status, c.Kind, c.Title, c.License, who), "human decision")
	return c, nil
}

// approvedItems are merged into a loop channel's playlist.
func (d *Discover) approvedItems(channel string) []Item {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []Item
	for _, c := range d.items {
		if c.Status == "approved" && c.Kind == "archive" && c.Channel == channel {
			out = append(out, Item{Src: c.Src, Title: c.Title, Desc: c.Desc, License: c.License, SourceURL: c.SourceURL, Dur: c.Dur})
		}
	}
	return out
}

func (d *Discover) list(status string) []*Candidate {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*Candidate
	for _, c := range d.items {
		if status == "" || c.Status == status {
			out = append(out, c)
		}
	}
	return out
}
