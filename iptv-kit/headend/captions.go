package main

// Live captions & translated subtitles. The AI service posts recognised/translated cues;
// they go out instantly over SSE (< 1.5 s on screen) and as segmented WebVTT tracks in
// the HLS manifests (one per language) for players and DVR.

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Cue struct {
	StartMs int64  `json:"startMs"` // wall clock
	EndMs   int64  `json:"endMs"`
	Text    string `json:"text"`
}

type Captions struct {
	mu   sync.Mutex
	cues map[string][]Cue // key channel|lang
}

func newCaptions() *Captions { return &Captions{cues: map[string][]Cue{}} }

func (c *Captions) add(ch, lang string, cs []Cue) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := ch + "|" + lang
	list := append(c.cues[k], cs...)
	cut := time.Now().Add(-15 * time.Minute).UnixMilli()
	i := 0
	for i < len(list) && list[i].EndMs < cut {
		i++
	}
	c.cues[k] = list[i:]
}

func (c *Captions) between(ch, lang string, a, b int64) []Cue {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Cue
	for _, q := range c.cues[ch+"|"+lang] {
		if q.EndMs > a && q.StartMs < b {
			out = append(out, q)
		}
	}
	return out
}

func vttTime(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

var langNames = map[string]string{"en": "English", "es": "Español", "fr": "Français", "pt": "Português", "ar": "العربية", "zh": "中文", "vi": "Tiếng Việt", "sw": "Kiswahili", "de": "Deutsch", "ht": "Kreyòl"}

func langName(l string) string {
	if n, ok := langNames[l]; ok {
		return n
	}
	return l
}

// subtitle playlist aligned to the video window: one WebVTT segment per media segment
func (x *Index) subPlaylist(lang string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var vid string
	for _, r := range x.rends {
		if !r.Info.Audio {
			vid = r.ID
			break
		}
	}
	segs := x.segs[vid]
	if len(segs) < 2 {
		return ""
	}
	base := x.msnBase()
	var b strings.Builder
	first := -1
	for _, s := range segs {
		if s.Complete {
			if first < 0 {
				first = s.Num
				fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n", int(x.cfg.SegmentSec+0.999), base+s.Num)
			}
			fmt.Fprintf(&b, "#EXTINF:%.3f,\nsub/%s/%s/%d.vtt\n", x.cfg.SegmentSec, x.run, lang, s.Num)
		}
	}
	return b.String()
}

func (x *Index) serveSubSegment(w http.ResponseWriter, caps *Captions, run, lang string, num int) {
	x.mu.RLock()
	runMs := x.runMs
	x.mu.RUnlock()
	segMs := int64(x.cfg.SegmentSec * 1000)
	a := runMs + int64(num-1)*segMs
	b := a + segMs
	var sb strings.Builder
	sb.WriteString("WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL:00:00:00.000\n\n")
	for _, q := range caps.between(x.ch.ID, lang, a, b) {
		fmt.Fprintf(&sb, "%s --> %s\n%s\n\n", vttTime(q.StartMs-runMs), vttTime(q.EndMs-runMs), q.Text)
	}
	w.Header().Set("Content-Type", "text/vtt")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write([]byte(sb.String()))
	_ = run
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
