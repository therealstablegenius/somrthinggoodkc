package main

// LL-HLS packager + origin. Watches the CMAF chunks FFmpeg writes and serves:
//   ll.m3u8            multivariant playlist
//   ll_<rid>.m3u8      media playlist with EXT-X-PART, blocking reload, preload hints, rendition reports
//   dash.mpd           FFmpeg's LL-DASH manifest, pinned to the current run
//   r/<run>/<file>     init/chunks; in-progress chunks stream as they are written

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Rend struct {
	ID   string
	Info InitInfo
	Kbps int
}

type Seg struct {
	Num      int
	Parts    []Part
	Complete bool
	parsed   int // bytes parsed so far
	WallMs   int64
}

func (s *Seg) dur(ts uint32) float64 {
	var d uint64
	for _, p := range s.Parts {
		d += p.Dur
	}
	return float64(d) / float64(ts)
}

type Index struct {
	cfg     *Config
	ch      *Channel
	root    string
	mu      sync.RWMutex
	run     string
	runDir  string
	runMs   int64
	rends   []Rend
	segs    map[string][]*Seg // recent segments per rendition
	onDone  func(run, rid string, s *Seg, dur float64)
	caps    *Captions
	version int64
}

func newIndex(cfg *Config, ch *Channel) *Index {
	return &Index{cfg: cfg, ch: ch, root: filepath.Join(cfg.DataDir, "live", ch.ID), segs: map[string][]*Seg{}}
}

func (x *Index) msnBase() int { return int(float64(x.runMs/1000) / x.cfg.SegmentSec) }

func (x *Index) Watch(stop <-chan struct{}) {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			x.scan()
		}
	}
}

func (x *Index) scan() {
	target, err := os.Readlink(filepath.Join(x.root, "current"))
	if err != nil {
		return
	}
	run := filepath.Base(target)
	x.mu.Lock()
	defer x.mu.Unlock()
	if run != x.run {
		x.run, x.runDir, x.rends, x.segs = run, filepath.Join(x.root, target), nil, map[string][]*Seg{}
		var meta struct{ StartMs int64 `json:"startMs"` }
		if b, err := os.ReadFile(filepath.Join(x.runDir, "run.json")); err == nil {
			json.Unmarshal(b, &meta)
		}
		x.runMs = meta.StartMs
	}
	if len(x.rends) == 0 {
		inits, _ := filepath.Glob(filepath.Join(x.runDir, "init-*.m4s"))
		if len(inits) < len(x.cfg.Ladder)+1 {
			return
		}
		sort.Slice(inits, func(i, j int) bool { return repNum(inits[i]) < repNum(inits[j]) })
		var rs []Rend
		for _, f := range inits {
			b, err := os.ReadFile(f)
			if err != nil {
				return
			}
			ii, err := parseInit(b)
			if err != nil {
				return
			}
			r := Rend{ID: strconv.Itoa(repNum(f)), Info: ii, Kbps: x.cfg.AudioKbps}
			if n := repNum(f); n < len(x.cfg.Ladder) {
				r.Kbps = x.cfg.Ladder[n].Bitrate
			}
			rs = append(rs, r)
		}
		x.rends = rs
	}
	changed := false
	for _, r := range x.rends {
		list := x.segs[r.ID]
		next := 1
		if len(list) > 0 {
			next = list[len(list)-1].Num
		}
		for {
			path := x.chunkPath(r.ID, next)
			fi, err := os.Stat(path)
			if err != nil {
				break
			}
			var s *Seg
			if len(list) > 0 && list[len(list)-1].Num == next {
				s = list[len(list)-1]
			} else {
				if len(list) > 0 { // previous segment is now complete
					prev := list[len(list)-1]
					x.parse(prev, r.ID, true)
					if !prev.Complete {
						prev.Complete = true
						changed = true
						if x.onDone != nil {
							go x.onDone(x.run, r.ID, prev, prev.dur(r.Info.Timescale))
						}
					}
				}
				s = &Seg{Num: next}
				list = append(list, s)
			}
			if int(fi.Size()) > s.parsed && x.parse(s, r.ID, false) {
				changed = true
			}
			if _, err := os.Stat(x.chunkPath(r.ID, next+1)); err != nil {
				break
			}
			next++
		}
		if len(list) > 12 {
			list = list[len(list)-12:]
		}
		x.segs[r.ID] = list
	}
	if changed {
		x.version++
	}
}

// parse reads any newly written chunks of a segment.
func (x *Index) parse(s *Seg, rid string, final bool) bool {
	f, err := os.Open(x.chunkPath(rid, s.Num))
	if err != nil {
		return false
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	if len(b) <= s.parsed && !final {
		return false
	}
	ps := parseParts(b)
	if len(ps) == len(s.Parts) {
		return false
	}
	s.Parts = ps
	if len(ps) > 0 {
		last := ps[len(ps)-1]
		s.parsed = last.Off + last.Len
		if s.WallMs == 0 {
			s.WallMs = ps[0].WallMs
		}
	}
	return true
}

func (x *Index) chunkPath(rid string, n int) string {
	return filepath.Join(x.runDir, fmt.Sprintf("chunk-%s-%06d.m4s", rid, n))
}

func repNum(path string) int {
	b := filepath.Base(path)
	b = strings.TrimSuffix(strings.TrimPrefix(b, "init-"), ".m4s")
	n, _ := strconv.Atoi(b)
	return n
}

func (x *Index) rend(id string) (Rend, bool) {
	for _, r := range x.rends {
		if r.ID == id {
			return r, true
		}
	}
	return Rend{}, false
}

// ---------- playlists ----------

func (x *Index) master() string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:9\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	var audio Rend
	for _, r := range x.rends {
		if r.Info.Audio {
			audio = r
			fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"Main\",DEFAULT=YES,AUTOSELECT=YES,CHANNELS=\"2\",URI=\"ll_%s.m3u8\"\n", r.ID)
		}
	}
	subs := ""
	for i, lang := range x.cfg.Captions.Languages {
		def := "NO"
		if i == 0 {
			def = "NO"
		}
		fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",LANGUAGE=\"%s\",NAME=\"%s\",DEFAULT=%s,AUTOSELECT=YES,URI=\"ll_sub_%s.m3u8\"\n", lang, langName(lang), def, lang)
		subs = ",SUBTITLES=\"subs\""
	}
	for _, r := range x.rends {
		if r.Info.Audio {
			continue
		}
		bw := (r.Kbps*107/100 + audio.Kbps) * 1000
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%dx%d,FRAME-RATE=%d.000,CODECS=\"%s,%s\",AUDIO=\"aud\"%s\nll_%s.m3u8\n",
			bw, (r.Kbps+audio.Kbps)*1000, r.Info.Width, r.Info.Height, x.cfg.FPS, r.Info.Codec, audio.Info.Codec, subs, r.ID)
	}
	return b.String()
}

// mediaPlaylist builds the LL-HLS playlist. Returns "" if the rendition isn't ready.
func (x *Index) mediaPlaylist(rid string) string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	r, ok := x.rend(rid)
	segs := x.segs[rid]
	if !ok || len(segs) < 2 {
		return ""
	}
	ts, base := r.Info.Timescale, x.msnBase()
	partTarget := x.cfg.PartSec
	for _, s := range segs {
		for _, p := range s.Parts {
			partTarget = math.Max(partTarget, float64(p.Dur)/float64(ts))
		}
	}
	window := segs
	if len(window) > 8 {
		window = window[len(window)-8:]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:9\n#EXT-X-TARGETDURATION:%d\n", int(math.Ceil(x.cfg.SegmentSec)))
	fmt.Fprintf(&b, "#EXT-X-SERVER-CONTROL:CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK=%.3f\n", partTarget*3.1)
	fmt.Fprintf(&b, "#EXT-X-PART-INF:PART-TARGET=%.3f\n", partTarget)
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", base+window[0].Num)
	fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"r/%s/init-%s.m4s\"\n", x.run, rid)
	if window[0].WallMs > 0 {
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", time.UnixMilli(window[0].WallMs).UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	uri := func(n int) string { return fmt.Sprintf("r/%s/chunk-%s-%06d.m4s", x.run, rid, n) }
	partsFrom := len(window) - 3
	var last *Seg
	for i, s := range window {
		if i >= partsFrom {
			for _, p := range s.Parts {
				ind := ""
				if p.Independent {
					ind = ",INDEPENDENT=YES"
				}
				fmt.Fprintf(&b, "#EXT-X-PART:DURATION=%.3f,URI=\"%s\",BYTERANGE=\"%d@%d\"%s\n", float64(p.Dur)/float64(ts), uri(s.Num), p.Len, p.Off, ind)
			}
		}
		if s.Complete {
			fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s\n", s.dur(ts), uri(s.Num))
		}
		last = s
	}
	// hint the next part so players can request it before it exists
	full := last.dur(ts) >= x.cfg.SegmentSec-x.cfg.PartSec/2 // all parts written, next file not created yet
	if last.Complete || full {
		fmt.Fprintf(&b, "#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"%s\",BYTERANGE-START=0\n", uri(last.Num+1))
	} else {
		off := 0
		if n := len(last.Parts); n > 0 {
			off = last.Parts[n-1].Off + last.Parts[n-1].Len
		}
		fmt.Fprintf(&b, "#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"%s\",BYTERANGE-START=%d\n", uri(last.Num), off)
	}
	for _, o := range x.rends {
		if o.ID == rid {
			continue
		}
		msn, part := x.lastPart(o.ID)
		if msn >= 0 {
			fmt.Fprintf(&b, "#EXT-X-RENDITION-REPORT:URI=\"ll_%s.m3u8\",LAST-MSN=%d,LAST-PART=%d\n", o.ID, base+msn, part)
		}
	}
	return b.String()
}

func (x *Index) lastPart(rid string) (int, int) {
	segs := x.segs[rid]
	for i := len(segs) - 1; i >= 0; i-- {
		if len(segs[i].Parts) > 0 {
			return segs[i].Num, len(segs[i].Parts) - 1
		}
	}
	return -1, -1
}

// ready reports whether a blocking request (_HLS_msn/_HLS_part) can be answered.
func (x *Index) ready(rid string, msn, part int) (ok bool, tooFar bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	n := msn - x.msnBase()
	lastNum, lastPart := x.lastPart(rid)
	if lastNum < 0 {
		return false, false
	}
	if n > lastNum+2 {
		return false, true
	}
	for _, s := range x.segs[rid] {
		if s.Num == n {
			if part < 0 {
				return s.Complete, false
			}
			return len(s.Parts) > part, false
		}
	}
	return n < lastNum || (n == lastNum && part <= lastPart), false
}

// ---------- HTTP ----------

func cors(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Headers", "Range, Content-Type")
	h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Age, Date")
	h.Set("Timing-Allow-Origin", "*")
}

func (x *Index) serve(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case rest == "ll.m3u8":
		m := x.master()
		if !strings.Contains(m, "STREAM-INF") {
			http.Error(w, "channel starting", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "public, max-age=10")
		io.WriteString(w, m)
	case strings.HasPrefix(rest, "ll_sub_") && strings.HasSuffix(rest, ".m3u8"):
		pl := x.subPlaylist(strings.TrimSuffix(strings.TrimPrefix(rest, "ll_sub_"), ".m3u8"))
		if pl == "" {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "public, max-age=1")
		io.WriteString(w, pl)
	case strings.HasPrefix(rest, "sub/"):
		p := strings.Split(strings.TrimSuffix(strings.TrimPrefix(rest, "sub/"), ".vtt"), "/")
		if len(p) != 3 {
			http.NotFound(w, r)
			return
		}
		x.serveSubSegment(w, x.caps, p[0], p[1], atoi(p[2]))
	case strings.HasPrefix(rest, "ll_") && strings.HasSuffix(rest, ".m3u8"):
		x.servePlaylist(w, r, strings.TrimSuffix(strings.TrimPrefix(rest, "ll_"), ".m3u8"))
	case rest == "dash.mpd":
		x.serveMPD(w)
	case strings.HasPrefix(rest, "r/"):
		x.serveFile(w, r, strings.TrimPrefix(rest, "r/"))
	default:
		http.NotFound(w, r)
	}
}

func (x *Index) servePlaylist(w http.ResponseWriter, r *http.Request, rid string) {
	q := r.URL.Query()
	if q.Has("_HLS_msn") {
		msn, _ := strconv.Atoi(q.Get("_HLS_msn"))
		part := -1
		if q.Has("_HLS_part") {
			part, _ = strconv.Atoi(q.Get("_HLS_part"))
		}
		deadline := time.Now().Add(time.Duration(x.cfg.SegmentSec*3*1000) * time.Millisecond)
		for {
			ok, far := x.ready(rid, msn, part)
			if far {
				http.Error(w, "msn too far ahead", http.StatusBadRequest)
				return
			}
			if ok || time.Now().After(deadline) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	pl := x.mediaPlaylist(rid)
	if pl == "" {
		http.Error(w, "rendition starting", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	// blocking responses are unique per query, so CDNs can cache them briefly
	w.Header().Set("Cache-Control", "public, max-age=1")
	io.WriteString(w, pl)
}

func (x *Index) serveMPD(w http.ResponseWriter) {
	x.mu.RLock()
	run, dir := x.run, x.runDir
	x.mu.RUnlock()
	b, err := os.ReadFile(filepath.Join(dir, "manifest.mpd"))
	if err != nil {
		http.Error(w, "channel starting", http.StatusServiceUnavailable)
		return
	}
	s := string(b)
	// pin segment URLs to this run so CDNs never mix runs
	if i := strings.Index(s, "<Period"); i > 0 && !strings.Contains(s, "<BaseURL>") {
		s = s[:i] + "<BaseURL>r/" + run + "/</BaseURL>\n\t" + s[i:]
	}
	w.Header().Set("Content-Type", "application/dash+xml")
	w.Header().Set("Cache-Control", "public, max-age=2")
	io.WriteString(w, s)
}

func (x *Index) segState(run, rid string, num int) (seg *Seg, live bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if run != x.run {
		return nil, false
	}
	for _, s := range x.segs[rid] {
		if s.Num == num {
			c := *s
			return &c, !s.Complete
		}
	}
	return nil, false
}

func (x *Index) serveFile(w http.ResponseWriter, r *http.Request, rel string) {
	parts := strings.SplitN(rel, "/", 2)
	if len(parts) != 2 || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	run, name := parts[0], parts[1]
	path := filepath.Join(x.root, "runs", run, filepath.FromSlash(name))
	switch {
	case strings.HasSuffix(name, ".jpg"):
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFile(w, r, path)
		return
	case strings.HasPrefix(name, "init-"):
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFile(w, r, path)
		return
	}
	var rid string
	var num int
	if _, err := fmt.Sscanf(name, "chunk-%s", &rid); err != nil {
		http.NotFound(w, r)
		return
	}
	f := strings.Split(strings.TrimSuffix(strings.TrimPrefix(name, "chunk-"), ".m4s"), "-")
	if len(f) != 2 {
		http.NotFound(w, r)
		return
	}
	rid = f[0]
	num, _ = strconv.Atoi(f[1])
	w.Header().Set("Content-Type", "video/mp4")
	// wait briefly for a hinted segment that hasn't been created yet
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(path); err == nil {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	seg, growing := x.segState(run, rid, num)
	if !growing {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFile(w, r, path)
		return
	}
	rng := r.Header.Get("Range")
	if rng != "" {
		x.serveGrowingRange(w, rng, run, rid, num, path, seg)
		return
	}
	x.streamGrowing(w, run, rid, num, path)
}

// serveGrowingRange answers byte-range part requests, including open-ended preload hints.
func (x *Index) serveGrowingRange(w http.ResponseWriter, rng, run, rid string, num int, path string, seg *Seg) {
	var start, end int
	end = -1
	spec := strings.TrimPrefix(rng, "bytes=")
	if a, b, ok := strings.Cut(spec, "-"); ok {
		start, _ = strconv.Atoi(a)
		if b != "" {
			end, _ = strconv.Atoi(b)
		}
	}
	deadline := time.Now().Add(time.Duration(x.cfg.SegmentSec*3*1000) * time.Millisecond)
	for time.Now().Before(deadline) {
		s, growing := x.segState(run, rid, num)
		if s == nil { // hinted segment not indexed yet
			time.Sleep(15 * time.Millisecond)
			continue
		}
		if end < 0 { // open-ended: deliver the part that starts at `start`
			for _, p := range s.Parts {
				if p.Off == start {
					end = p.Off + p.Len - 1
				}
			}
		}
		if end >= 0 && s.parsed > end || !growing {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	if end < 0 || int64(end) >= fi.Size() {
		end = int(fi.Size()) - 1
	}
	if start > end {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", fi.Size()))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/*", start, end))
	w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.WriteHeader(http.StatusPartialContent)
	f.Seek(int64(start), io.SeekStart)
	io.CopyN(w, f, int64(end-start+1))
}

// streamGrowing sends a segment while FFmpeg is still writing it (chunked transfer for LL-DASH).
func (x *Index) streamGrowing(w http.ResponseWriter, run, rid string, num int, path string) {
	f, err := os.Open(path)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	defer f.Close()
	w.Header().Set("Cache-Control", "no-store")
	fl, _ := w.(http.Flusher)
	bw := bufio.NewWriterSize(w, 64<<10)
	buf := make([]byte, 64<<10)
	deadline := time.Now().Add(time.Duration(x.cfg.SegmentSec*4*1000) * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := bw.Write(buf[:n]); werr != nil {
				return
			}
			continue
		}
		bw.Flush()
		if fl != nil {
			fl.Flush()
		}
		if err == io.EOF {
			if _, growing := x.segState(run, rid, num); !growing {
				// one last read in case the tail landed after our check
				n, _ := f.Read(buf)
				bw.Write(buf[:n])
				bw.Flush()
				return
			}
			time.Sleep(10 * time.Millisecond)
		} else if err != nil {
			return
		}
	}
	bw.Flush()
}
