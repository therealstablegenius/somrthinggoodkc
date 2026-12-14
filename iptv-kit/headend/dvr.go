package main

// Cloud DVR / catch-up: every finished segment is logged (and archived to R2 when
// configured); timeshift playlists are built for any window inside the DVR range,
// with WebVTT thumbnail sprites for scrubbing.

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type segRec struct {
	Run    string
	Num    int
	WallMs int64
	DurMs  int64
}

type DVR struct {
	cfg   *Config
	ch    *Channel
	root  string
	mu    sync.Mutex
	files map[string]*os.File
	up    chan [3]string // run, rid, file
}

func newDVR(cfg *Config, ch *Channel) *DVR {
	d := &DVR{cfg: cfg, ch: ch, root: filepath.Join(cfg.DataDir, "live", ch.ID), files: map[string]*os.File{}, up: make(chan [3]string, 4096)}
	if cfg.Archive.Endpoint != "" && cfg.Archive.AccessKey != "" {
		for i := 0; i < 4; i++ {
			go d.uploader()
		}
	}
	return d
}

func (d *DVR) logPath(rid string) string { return filepath.Join(d.root, "index-"+rid+".log") }

// done is called by the index when a segment completes.
func (d *DVR) done(run, rid string, s *Seg, dur float64) {
	d.mu.Lock()
	f := d.files[rid]
	if f == nil {
		f, _ = os.OpenFile(d.logPath(rid), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		d.files[rid] = f
	}
	wall := s.WallMs
	if wall == 0 {
		wall = time.Now().UnixMilli() - int64(dur*1000)
	}
	if f != nil {
		fmt.Fprintf(f, "%s %d %d %d\n", run, s.Num, wall, int64(dur*1000))
	}
	d.mu.Unlock()
	// thumbnail sprites: one 5x5 sheet (10 s per thumb) per 125 segments of the smallest video rung
	if rid == strconv.Itoa(len(d.cfg.Ladder)-1) && s.Num%spriteSegs == 0 {
		go d.sprite(run, rid, s.Num, wall)
	}
	if cap(d.up) > 0 && d.cfg.Archive.AccessKey != "" {
		name := fmt.Sprintf("chunk-%s-%06d.m4s", rid, s.Num)
		select {
		case d.up <- [3]string{run, rid, name}:
		default:
			log.Printf("[%s] archive queue full, skipping %s", d.ch.ID, name)
		}
		if s.Num == 1 {
			d.up <- [3]string{run, rid, "init-" + rid + ".m4s"}
		}
	}
}

func (d *DVR) records(rid string, fromMs, toMs int64) []segRec {
	f, err := os.Open(d.logPath(rid))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []segRec
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) != 4 {
			continue
		}
		var r segRec
		r.Run = p[0]
		r.Num, _ = strconv.Atoi(p[1])
		r.WallMs, _ = strconv.ParseInt(p[2], 10, 64)
		r.DurMs, _ = strconv.ParseInt(p[3], 10, 64)
		if r.WallMs+r.DurMs >= fromMs && r.WallMs <= toMs {
			out = append(out, r)
		}
	}
	return out
}

// window parses ?start=&end= (unix seconds); defaults to the last 2 hours; max 12 h per playlist.
func window(r *http.Request, dvrHours float64) (int64, int64, bool) {
	now := time.Now().UnixMilli()
	end := now
	live := true
	if v, err := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64); err == nil && v*1000 < now {
		end, live = v*1000, false
	}
	start := end - 2*3600*1000
	if v, err := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64); err == nil {
		start = v * 1000
	}
	if end-start > 12*3600*1000 {
		start = end - 12*3600*1000
	}
	if min := now - int64(dvrHours*3600*1000); start < min {
		start = min
	}
	return start, end, live
}

func (d *DVR) serve(w http.ResponseWriter, r *http.Request, rest string, idx *Index) {
	cors(w)
	q := r.URL.RawQuery
	if q != "" {
		q = "?" + q
	}
	switch {
	case rest == "dvr.m3u8":
		idx.mu.RLock()
		rends := idx.rends
		idx.mu.RUnlock()
		var b strings.Builder
		b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-INDEPENDENT-SEGMENTS\n")
		var aud Rend
		for _, x := range rends {
			if x.Info.Audio {
				aud = x
				fmt.Fprintf(&b, "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",NAME=\"Main\",DEFAULT=YES,AUTOSELECT=YES,URI=\"%s.m3u8%s\"\n", x.ID, q)
			}
		}
		for _, x := range rends {
			if !x.Info.Audio {
				fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s,%s\",AUDIO=\"aud\"\n%s.m3u8%s\n",
					(x.Kbps*107/100+aud.Kbps)*1000, x.Info.Width, x.Info.Height, x.Info.Codec, aud.Info.Codec, x.ID, q)
			}
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "public, max-age=2")
		io.WriteString(w, b.String())
	case rest == "thumbs.vtt":
		d.serveVTT(w, r)
	case strings.HasSuffix(rest, ".m3u8"):
		d.servePlaylist(w, r, strings.TrimSuffix(rest, ".m3u8"))
	default:
		http.NotFound(w, r)
	}
}

func (d *DVR) servePlaylist(w http.ResponseWriter, r *http.Request, rid string) {
	from, to, live := window(r, d.cfg.DVRHours)
	recs := d.records(rid, from, to)
	if len(recs) == 0 {
		http.Error(w, "nothing recorded in that window", http.StatusNotFound)
		return
	}
	var b strings.Builder
	typ := "VOD"
	if live {
		typ = "EVENT"
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-PLAYLIST-TYPE:%s\n#EXT-X-MEDIA-SEQUENCE:0\n", int(d.cfg.SegmentSec+0.999), typ)
	lastRun := ""
	for i, s := range recs {
		if s.Run != lastRun {
			if i > 0 {
				b.WriteString("#EXT-X-DISCONTINUITY\n")
			}
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"%s\"\n", d.segURL(s.Run, "init-"+rid+".m4s"))
			lastRun = s.Run
		}
		if i == 0 || s.Run != recs[i-1].Run || i%15 == 0 {
			fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", time.UnixMilli(s.WallMs).UTC().Format("2006-01-02T15:04:05.000Z"))
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\n%s\n", float64(s.DurMs)/1000, d.segURL(s.Run, fmt.Sprintf("chunk-%s-%06d.m4s", rid, s.Num)))
	}
	if !live {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "public, max-age=2")
	io.WriteString(w, b.String())
}

// segURL points at the local copy while it exists, otherwise at the R2 archive (served by the edge).
func (d *DVR) segURL(run, name string) string {
	if _, err := os.Stat(filepath.Join(d.root, "runs", run, name)); err == nil || d.cfg.Archive.PublicBase == "" {
		return fmt.Sprintf("../../live/%s/r/%s/%s", d.ch.ID, run, name)
	}
	return fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(d.cfg.Archive.PublicBase, "/"), d.ch.ID, run, name)
}

// serveVTT: thumbnail cues for a timeshift window; times are relative to ?start.
func (d *DVR) serveVTT(w http.ResponseWriter, r *http.Request) {
	from, to, _ := window(r, d.cfg.DVRHours)
	runs, _ := filepath.Glob(filepath.Join(d.root, "runs", "*", "run.json"))
	sort.Strings(runs)
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	ts := func(ms int64) string {
		if ms < 0 {
			ms = 0
		}
		return fmt.Sprintf("%02d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
	}
	for _, rj := range runs {
		var meta struct{ StartMs int64 `json:"startMs"` }
		if bb, err := os.ReadFile(rj); err == nil {
			json.Unmarshal(bb, &meta)
		}
		run := filepath.Base(filepath.Dir(rj))
		sprites, _ := filepath.Glob(filepath.Join(filepath.Dir(rj), "sprites", "sprite-*.json"))
		sort.Strings(sprites)
		for _, sj := range sprites {
			var sm struct{ StartMs int64 `json:"startMs"` }
			if bb, err := os.ReadFile(sj); err == nil {
				json.Unmarshal(bb, &sm)
			}
			k := atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(sj), "sprite-"), ".json"))
			for i := 0; i < 25; i++ {
				t0 := sm.StartMs + int64(i)*10000
				if t0+10000 < from || t0 > to {
					continue
				}
				fmt.Fprintf(&b, "%s --> %s\n../../live/%s/r/%s/sprites/sprite-%06d.jpg#xywh=%d,%d,160,90\n\n",
					ts(t0-from), ts(t0-from+10000), d.ch.ID, run, k, (i%5)*160, (i/5)*90)
			}
		}
	}
	w.Header().Set("Content-Type", "text/vtt")
	w.Header().Set("Cache-Control", "public, max-age=30")
	io.WriteString(w, b.String())
}

const spriteSegs = 125

func (d *DVR) sprite(run, rid string, last int, lastWall int64) {
	dir := filepath.Join(d.root, "runs", run)
	tmp, err := os.CreateTemp("", "spr-*.mp4")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	for _, name := range append([]string{"init-" + rid + ".m4s"}, func() []string {
		var l []string
		for n := last - spriteSegs + 1; n <= last; n++ {
			l = append(l, fmt.Sprintf("chunk-%s-%06d.m4s", rid, n))
		}
		return l
	}()...) {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			tmp.Write(b)
		}
	}
	tmp.Close()
	k := last/spriteSegs - 1
	out := filepath.Join(dir, "sprites", fmt.Sprintf("sprite-%06d.jpg", k))
	os.MkdirAll(filepath.Dir(out), 0o755)
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-i", tmp.Name(),
		"-vf", "fps=1/10,scale=160:90,tile=5x5", "-frames:v", "1", "-q:v", "6", out)
	if err := cmd.Run(); err != nil {
		log.Printf("[%s] sprite: %v", d.ch.ID, err)
		return
	}
	start := lastWall - int64(float64(spriteSegs-1)*d.cfg.SegmentSec*1000)
	os.WriteFile(strings.TrimSuffix(out, ".jpg")+".json", []byte(fmt.Sprintf(`{"startMs":%d}`, start)), 0o644)
}

// Prune removes local segments older than LocalHours, old empty runs, and trims logs past DVRHours.
func (d *DVR) Prune() {
	cut := time.Now().Add(-time.Duration(d.cfg.LocalHours * float64(time.Hour)))
	cur, _ := os.Readlink(filepath.Join(d.root, "current"))
	runs, _ := filepath.Glob(filepath.Join(d.root, "runs", "*"))
	for _, rd := range runs {
		files, _ := filepath.Glob(filepath.Join(rd, "chunk-*.m4s"))
		left := 0
		for _, f := range files {
			if fi, err := os.Stat(f); err == nil && fi.ModTime().Before(cut) {
				os.Remove(f)
			} else {
				left++
			}
		}
		if left == 0 && filepath.Base(rd) != filepath.Base(cur) {
			if fi, err := os.Stat(rd); err == nil && fi.ModTime().Before(cut) && d.cfg.Archive.AccessKey != "" {
				os.RemoveAll(rd) // archived to R2; sprites/inits live there too
			}
		}
	}
	keepMs := time.Now().Add(-time.Duration(d.cfg.DVRHours * float64(time.Hour))).UnixMilli()
	d.mu.Lock()
	defer d.mu.Unlock()
	logs, _ := filepath.Glob(filepath.Join(d.root, "index-*.log"))
	for _, lp := range logs {
		b, err := os.ReadFile(lp)
		if err != nil {
			continue
		}
		var keep bytes.Buffer
		dropped := 0
		for _, line := range strings.Split(string(b), "\n") {
			p := strings.Fields(line)
			if len(p) == 4 {
				if ms, _ := strconv.ParseInt(p[2], 10, 64); ms >= keepMs {
					keep.WriteString(line + "\n")
					continue
				}
				dropped++
			}
		}
		if dropped > 0 {
			rid := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(lp), "index-"), ".log")
			if f := d.files[rid]; f != nil {
				f.Close()
				delete(d.files, rid)
			}
			os.WriteFile(lp+".tmp", keep.Bytes(), 0o644)
			os.Rename(lp+".tmp", lp)
		}
	}
}

// ---------- R2 archive (S3 API, SigV4) ----------

func (d *DVR) uploader() {
	for job := range d.up {
		run, _, name := job[0], job[1], job[2]
		path := filepath.Join(d.root, "runs", run, name)
		body, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		key := strings.Trim(d.cfg.Archive.Prefix, "/") + "/" + d.ch.ID + "/" + run + "/" + name
		for try := 0; try < 3; try++ {
			if err = s3Put(d.cfg, key, body, "video/mp4"); err == nil {
				break
			}
			time.Sleep(time.Duration(try+1) * time.Second)
		}
		if err != nil {
			log.Printf("[%s] archive %s: %v", d.ch.ID, key, err)
		}
	}
}

func s3Put(c *Config, key string, body []byte, ctype string) error {
	a := c.Archive
	host := strings.TrimPrefix(strings.TrimPrefix(a.Endpoint, "https://"), "http://")
	path := "/" + a.Bucket + "/" + key
	now := time.Now().UTC()
	amz, day := now.Format("20060102T150405Z"), now.Format("20060102")
	sum := sha256.Sum256(body)
	ph := hex.EncodeToString(sum[:])
	canon := strings.Join([]string{"PUT", uriEncode(path), "", "content-type:" + ctype, "host:" + host,
		"x-amz-content-sha256:" + ph, "x-amz-date:" + amz, "", "content-type;host;x-amz-content-sha256;x-amz-date", ph}, "\n")
	ch := sha256.Sum256([]byte(canon))
	scope := day + "/auto/s3/aws4_request"
	sts := "AWS4-HMAC-SHA256\n" + amz + "\n" + scope + "\n" + hex.EncodeToString(ch[:])
	k := hmacSHA([]byte("AWS4"+a.SecretKey), day)
	k = hmacSHA(k, "auto")
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, sts))
	req, _ := http.NewRequest("PUT", "https://"+host+uriEncode(path), bytes.NewReader(body))
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("x-amz-content-sha256", ph)
	req.Header.Set("x-amz-date", amz)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date, Signature=%s", a.AccessKey, scope, sig))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s: %s", resp.Status, b)
	}
	return nil
}

func hmacSHA(k []byte, s string) []byte {
	m := hmac.New(sha256.New, k)
	m.Write([]byte(s))
	return m.Sum(nil)
}

func uriEncode(p string) string {
	var b strings.Builder
	for _, c := range []byte(p) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.~/", rune(c)) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
