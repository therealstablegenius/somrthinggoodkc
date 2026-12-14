package main

// Playout engine. One long-lived encoder per channel; sources (live feed, files,
// slate) are decoded to raw video + PCM and fed in by a Go pacer that owns the clock.
// Raw streams have no headers, so switching sources never breaks the encoder:
// segment numbering, timestamps and the viewer's stream all continue unbroken.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Status struct {
	Channel string    `json:"channel"`
	Mode    string    `json:"mode"` // starting | live | slate | loop | override
	Title   string    `json:"title"`
	Since   time.Time `json:"since"`
	Run     string    `json:"run"`
	Item    int       `json:"item"`
}

type Playout struct {
	cfg      *Config
	ch       *Channel
	root     string
	hub      *Hub
	mu       sync.Mutex
	st       Status
	override string
	kick     chan struct{} // interrupt the current source (override changed)

	frames   chan []byte
	aMu      sync.Mutex
	aCond    *sync.Cond
	aBuf     []byte
	liveMode bool

	fsize, abpf int
	items       []Item
	itemsAt     time.Time
	tele        *Telemetry
	disc        *Discover
	ledger      *Ledger
	backupUntil time.Time
	tapMu       sync.Mutex
	taps        map[chan []byte]bool
}

func newPlayout(cfg *Config, ch *Channel, hub *Hub) *Playout {
	p := &Playout{cfg: cfg, ch: ch, hub: hub, root: filepath.Join(cfg.DataDir, "live", ch.ID), kick: make(chan struct{}, 1)}
	p.aCond = sync.NewCond(&p.aMu)
	p.fsize = cfg.Canvas[0] * cfg.Canvas[1] * 3 / 2
	p.abpf = 48000 / cfg.FPS * 4
	p.frames = make(chan []byte, 6)
	p.st = Status{Channel: ch.ID, Mode: "starting", Since: time.Now()}
	return p
}

func (p *Playout) status() Status { p.mu.Lock(); defer p.mu.Unlock(); return p.st }

func (p *Playout) setStatus(mode, title string, item int) {
	p.mu.Lock()
	changed := p.st.Mode != mode || p.st.Title != title || p.st.Item != item
	p.st.Mode, p.st.Title, p.st.Item = mode, title, item
	if changed {
		p.st.Since = time.Now()
	}
	s := p.st
	p.mu.Unlock()
	if changed && p.hub != nil {
		p.hub.publish("status", s)
	}
}

// tap fans the on-air audio out to AI listeners as 16 kHz mono s16le (3:1 decimation of a 2-tap average).
func (p *Playout) tap(chunk []byte) {
	p.tapMu.Lock()
	defer p.tapMu.Unlock()
	if len(p.taps) == 0 {
		return
	}
	out := make([]byte, 0, len(chunk)/12+2)
	for i := 0; i+12 <= len(chunk); i += 12 { // 3 stereo frames -> 1 mono sample
		var sum int
		for f := 0; f < 3; f++ {
			l := int(int16(uint16(chunk[i+f*4]) | uint16(chunk[i+f*4+1])<<8))
			r := int(int16(uint16(chunk[i+f*4+2]) | uint16(chunk[i+f*4+3])<<8))
			sum += l + r
		}
		v := int16(sum / 6)
		out = append(out, byte(v), byte(uint16(v)>>8))
	}
	for c := range p.taps {
		select {
		case c <- out:
		default:
		}
	}
}

func (p *Playout) Tap() (chan []byte, func()) {
	c := make(chan []byte, 256)
	p.tapMu.Lock()
	if p.taps == nil {
		p.taps = map[chan []byte]bool{}
	}
	p.taps[c] = true
	p.tapMu.Unlock()
	return c, func() { p.tapMu.Lock(); delete(p.taps, c); p.tapMu.Unlock() }
}

// Degraded is called by telemetry before a feed fails outright: move to the backup.
func (p *Playout) Degraded(reason string) {
	if p.ch.Type != "live" || p.ch.Backup == "" {
		p.ledger.Record(p.ch.ID, "stream.degraded", reason+"; no backup configured", "automated: EWMA/z-score")
		return
	}
	p.mu.Lock()
	p.backupUntil = time.Now().Add(5 * time.Minute)
	p.mu.Unlock()
	select {
	case p.kick <- struct{}{}:
	default:
	}
	p.ledger.Record(p.ch.ID, "stream.failover", reason+"; switched to backup for 5 minutes", "automated: EWMA/z-score")
	if p.hub != nil {
		p.hub.publish("failover", map[string]string{"channel": p.ch.ID, "reason": reason})
	}
}

// SetOverride puts an emergency source on air ("" returns to normal).
func (p *Playout) SetOverride(url string) {
	p.mu.Lock()
	p.override = url
	p.mu.Unlock()
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (p *Playout) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := p.runEncoder(ctx); err != nil && ctx.Err() == nil {
			log.Printf("[%s] encoder stopped: %v; restarting in 2s", p.ch.ID, err)
			time.Sleep(2 * time.Second)
		}
	}
}

func (p *Playout) runEncoder(ctx context.Context) error {
	run := time.Now().UTC().Format("20060102T150405")
	runDir := filepath.Join(p.root, "runs", run)
	if err := os.MkdirAll(filepath.Join(runDir, "sprites"), 0o755); err != nil {
		return err
	}
	meta, _ := json.Marshal(map[string]any{"run": run, "startMs": time.Now().UnixMilli(), "fps": p.cfg.FPS, "ladder": p.cfg.Ladder})
	os.WriteFile(filepath.Join(runDir, "run.json"), meta, 0o644)
	// "current" symlink flips atomically to the new run
	tmp := filepath.Join(p.root, ".current")
	os.Remove(tmp)
	os.Symlink(filepath.Join("runs", run), tmp)
	os.Rename(tmp, filepath.Join(p.root, "current"))
	p.mu.Lock()
	p.st.Run = run
	p.mu.Unlock()

	ectx, cancel := context.WithCancel(ctx)
	defer cancel()
	ar, aw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ectx, "ffmpeg", encoderArgs(p.cfg, runDir)...)
	cmd.ExtraFiles = []*os.File{ar} // fd 3 = PCM audio
	vIn, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = prefixLog(p.ch.ID + " enc")
	if err := cmd.Start(); err != nil {
		return err
	}
	ar.Close()
	log.Printf("[%s] encoder up, run %s (%s, %d rungs)", p.ch.ID, run, p.cfg.Encoder, len(p.cfg.Ladder))
	go p.sources(ectx)
	perr := make(chan error, 1)
	go func() { perr <- p.pace(ectx, vIn, aw) }()
	werr := cmd.Wait()
	cancel()
	aw.Close()
	<-perr
	return werr
}

// pace writes exactly one frame + one frame of audio per tick, forever.
func (p *Playout) pace(ctx context.Context, vIn io.WriteCloser, aOut *os.File) error {
	defer vIn.Close()
	last := make([]byte, p.fsize)
	y := p.cfg.Canvas[0] * p.cfg.Canvas[1]
	for i := range last {
		if i < y {
			last[i] = 16
		} else {
			last[i] = 128
		}
	}
	silence := make([]byte, p.abpf)
	// audio goes through its own writer so a slow audio pipe can never stall video (or vice versa)
	aq := make(chan []byte, p.cfg.FPS*4)
	go func() {
		var sent int64
		t0 := time.Now()
		for c := range aq {
			sent += int64(len(c))
			if os.Getenv("HEADEND_DEBUG") != "" && time.Since(t0) > 5*time.Second {
				log.Printf("[%s] audio bytes sent %d", p.ch.ID, sent)
				t0 = time.Now()
			}
			if _, err := aOut.Write(c); err != nil {
				log.Printf("[%s] audio pipe: %v", p.ch.ID, err)
				for range aq {
				}
				return
			}
		}
	}()
	defer close(aq)
	frameDur := time.Second / time.Duration(p.cfg.FPS)
	start := time.Now()
	for n := int64(0); ; n++ {
		if ctx.Err() != nil {
			return nil
		}
		if d := time.Until(start.Add(time.Duration(n) * frameDur)); d > 0 {
			time.Sleep(d)
		} else if d < -2*time.Second { // fell far behind (e.g. host stalled): resync the clock
			start = time.Now().Add(-time.Duration(n) * frameDur)
		}
		select {
		case f := <-p.frames:
			last = f
			p.tele.tick(true)
		default: // source hiccup: hold the last picture
			p.tele.tick(false)
		}
		if _, err := vIn.Write(last); err != nil {
			return err
		}
		p.aMu.Lock()
		chunk := silence
		if len(p.aBuf) >= p.abpf {
			chunk = append([]byte(nil), p.aBuf[:p.abpf]...)
			p.aBuf = p.aBuf[p.abpf:]
		}
		p.aCond.Broadcast()
		p.aMu.Unlock()
		select {
		case aq <- chunk:
		default: // encoder not reading audio yet (startup): drop rather than block
		}
		p.tap(chunk)
	}
}

// sources keeps something on air: override > live feed > backup > slate, or the loop schedule.
func (p *Playout) sources(ctx context.Context) {
	for ctx.Err() == nil {
		p.mu.Lock()
		ov := p.override
		p.mu.Unlock()
		if ov != "" {
			p.liveMode = true
			if p.probeOK(ov) {
				p.setStatus("override", "Special broadcast", -1)
				p.decode(ctx, ov, 0, "", true)
			} else {
				p.slateFor(ctx, 5*time.Second)
			}
			continue
		}
		if p.ch.Type == "live" {
			p.liveMode = true
			src := ""
			p.mu.Lock()
			preferBackup := time.Now().Before(p.backupUntil)
			p.mu.Unlock()
			if preferBackup && p.ch.Backup != "" && p.probeOK(p.ch.Backup) {
				src = p.ch.Backup
			} else if p.probeOK(p.ch.Input) {
				src = p.ch.Input
			} else if p.ch.Backup != "" && p.probeOK(p.ch.Backup) {
				src = p.ch.Backup
			}
			if src == "" {
				p.slateFor(ctx, 5*time.Second)
				continue
			}
			p.setStatus("live", p.ch.Name+" · Live", -1)
			p.decode(ctx, src, 0, p.labelText(), false)
			continue
		}
		// loop channel: align to the shared schedule so every viewer sees the same moment
		p.liveMode = false
		items := p.loadItems()
		if len(items) == 0 {
			p.slateFor(ctx, 10*time.Second)
			continue
		}
		i, off := loopPosition(items, p.epoch(), time.Now())
		it := items[i]
		p.setStatus("loop", it.Title, i)
		if !p.decode(ctx, it.Src, off, "", false) {
			time.Sleep(time.Second) // bad item: skip it next time round
		}
	}
}

func (p *Playout) epoch() time.Time {
	if t, err := time.Parse(time.RFC3339, p.ch.Epoch); err == nil {
		return t
	}
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
}

func loopPosition(items []Item, epoch, now time.Time) (int, float64) {
	var total float64
	for _, it := range items {
		total += it.Dur
	}
	if total <= 0 {
		return 0, 0
	}
	t := now.Sub(epoch).Seconds()
	t = t - float64(int64(t/total))*total
	if t < 0 {
		t += total
	}
	for i, it := range items {
		if t < it.Dur {
			return i, t
		}
		t -= it.Dur
	}
	return 0, 0
}

func (p *Playout) labelText() string {
	if p.ch.Label != "" {
		return p.ch.Label
	}
	return p.ch.Name
}

func (p *Playout) slateFor(ctx context.Context, d time.Duration) {
	p.setStatus("slate", p.cfg.Brand.Slate, -1)
	sctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	p.decode(sctx, "slate", 0, p.labelText(), false)
}

// decode runs one source until it ends, fails, the context ends, or an override kicks in.
func (p *Playout) decode(ctx context.Context, src string, offset float64, label string, isOverride bool) bool {
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.kick:
			cancel()
		case <-dctx.Done():
		}
	}()
	info := probeInfo{HasVideo: true, HasAudio: true}
	if src != "slate" {
		info = probe(src)
	}
	ar, aw, err := os.Pipe()
	if err != nil {
		return false
	}
	cmd := exec.CommandContext(dctx, "ffmpeg", decoderArgs(p.cfg, src, offset, info, label)...)
	cmd.ExtraFiles = []*os.File{aw}
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = prefixLog(p.ch.ID + " dec")
	if err := cmd.Start(); err != nil {
		ar.Close()
		aw.Close()
		return false
	}
	aw.Close()
	var vFrames, aBytes int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // audio reader
		defer wg.Done()
		buf := make([]byte, p.abpf)
		for {
			n, err := io.ReadFull(ar, buf)
			if n > 0 {
				p.pushAudio(dctx, buf[:n])
				aBytes += int64(n)
			}
			if err != nil {
				return
			}
		}
	}()
	r := bufio.NewReaderSize(out, p.fsize)
	for {
		f := make([]byte, p.fsize)
		if _, err := io.ReadFull(r, f); err != nil {
			break
		}
		vFrames++
		if p.liveMode {
			select { // live: never let a fast source build delay; drop instead
			case p.frames <- f:
			default:
			}
		} else {
			select {
			case p.frames <- f:
			case <-dctx.Done():
			}
		}
	}
	cmd.Wait()
	ar.Close()
	wg.Wait()
	// keep audio aligned to video across source switches
	if want := vFrames * int64(p.abpf); aBytes < want && want-aBytes < int64(p.abpf)*int64(p.cfg.FPS)*2 {
		p.pushAudio(ctx, make([]byte, want-aBytes))
	}
	return vFrames > int64(p.cfg.FPS)
}

func (p *Playout) pushAudio(ctx context.Context, b []byte) {
	p.aMu.Lock()
	defer p.aMu.Unlock()
	max := p.abpf * p.cfg.FPS / 2 // 0.5 s
	if p.liveMode {
		p.aBuf = append(p.aBuf, b...)
		if len(p.aBuf) > max {
			p.aBuf = p.aBuf[len(p.aBuf)-max:]
		}
		return
	}
	for len(p.aBuf) > max*2 && ctx.Err() == nil {
		p.aCond.Wait()
	}
	p.aBuf = append(p.aBuf, b...)
}

func (p *Playout) probeOK(url string) bool {
	if url == "" {
		return false
	}
	i := probe(url)
	return i.HasVideo || i.HasAudio
}

// loadItems: explicit items, else every media file in the channel folder (sorted).
func (p *Playout) loadItems() []Item {
	if p.items != nil && time.Since(p.itemsAt) < time.Minute {
		return p.items
	}
	p.itemsAt = time.Now()
	items := append([]Item(nil), p.ch.Items...)
	if p.disc != nil {
		items = append(items, p.disc.approvedItems(p.ch.ID)...)
	}
	if p.ch.Dir != "" {
		files, _ := filepath.Glob(filepath.Join(p.ch.Dir, "*"))
		for _, f := range files {
			ext := strings.ToLower(filepath.Ext(f))
			if ext == ".mp4" || ext == ".mov" || ext == ".mkv" || ext == ".mxf" || ext == ".ts" || ext == ".m4v" {
				t := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
				items = append(items, Item{Src: f, Title: strings.ReplaceAll(t, "_", " "), License: p.ch.License})
			}
		}
	}
	for i := range items {
		if items[i].Dur <= 0 {
			items[i].Dur = probeDuration(items[i].Src)
		}
	}
	var ok []Item
	for _, it := range items {
		if it.Dur > 1 {
			ok = append(ok, it)
		}
	}
	p.items = ok
	return ok
}

type lineLogger struct{ prefix string }

func (l lineLogger) Write(b []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			log.Printf("[%s] %s", l.prefix, line)
		}
	}
	return len(b), nil
}

func prefixLog(p string) io.Writer { return lineLogger{p} }

var _ = fmt.Sprintf
