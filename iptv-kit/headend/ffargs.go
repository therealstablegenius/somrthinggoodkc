package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// encoderArgs: raw video (stdin) + PCM (fd 3) -> branded ABR ladder -> CMAF chunks
// (LL-DASH manifest; the headend builds LL-HLS from the same chunks) + thumbnail sprites.
func encoderArgs(c *Config, runDir string) []string {
	W, H, fps := c.Canvas[0], c.Canvas[1], c.FPS
	gop := int(float64(fps) * c.GopSec)
	lv := "warning"
	if v := os.Getenv("HEADEND_FFLOG"); v != "" {
		lv = v
	}
	a := []string{"-hide_banner", "-loglevel", lv, "-nostats",
		"-probesize", "32", "-analyzeduration", "0", "-thread_queue_size", "64",
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", fmt.Sprintf("%dx%d", W, H), "-framerate", strconv.Itoa(fps), "-i", "pipe:0",
		"-probesize", "32", "-analyzeduration", "0", "-thread_queue_size", "4096",
		"-f", "s16le", "-ar", "48000", "-ac", "2", "-i", "pipe:3"}
	n := len(c.Ladder)
	var fc strings.Builder
	src := "[0:v]"
	if c.Bug != "" {
		a = append(a, "-loop", "1", "-i", c.Bug)
		fmt.Fprintf(&fc, "[2:v]scale=-1:%d[bug];[0:v][bug]overlay=W-w-%d:H-h-%d:shortest=1[bv];", H/9, H/36, H/36)
		src = "[bv]"
	}
	fmt.Fprintf(&fc, "%ssplit=%d", src, n)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&fc, "[s%d]", i)
	}
	fc.WriteString(";")
	for i, r := range c.Ladder {
		if r.Width == W && r.Height == H {
			fmt.Fprintf(&fc, "[s%d]null[v%d];", i, i)
		} else {
			fmt.Fprintf(&fc, "[s%d]scale=%d:%d:flags=bicubic[v%d];", i, r.Width, r.Height, i)
		}
	}
	a = append(a, "-filter_complex", strings.TrimSuffix(fc.String(), ";"))
	for i, r := range c.Ladder {
		si := strconv.Itoa(i)
		a = append(a, "-map", fmt.Sprintf("[v%d]", i))
		if c.Encoder == "nvenc" {
			a = append(a, "-c:v:"+si, "h264_nvenc", "-preset:v:"+si, "p4", "-tune:v:"+si, "ll", "-rc:v:"+si, "cbr",
				"-forced-idr:v:"+si, "1", "-no-scenecut:v:"+si, "1", "-bf:v:"+si, "0")
		} else {
			a = append(a, "-c:v:"+si, "libx264", "-preset:v:"+si, "veryfast", "-tune:v:"+si, "zerolatency", "-sc_threshold:v:"+si, "0")
		}
		a = append(a, "-profile:v:"+si, "high", "-pix_fmt:v:"+si, "yuv420p",
			"-b:v:"+si, fmt.Sprintf("%dk", r.Bitrate), "-maxrate:v:"+si, fmt.Sprintf("%dk", r.Bitrate*107/100),
			"-bufsize:v:"+si, fmt.Sprintf("%dk", r.Bitrate*3/2), "-g:v:"+si, strconv.Itoa(gop), "-keyint_min:v:"+si, strconv.Itoa(gop))
	}
	a = append(a, "-map", "1:a", "-c:a", "aac", "-b:a", fmt.Sprintf("%dk", c.AudioKbps), "-ar", "48000", "-ac", "2",
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%g)", c.GopSec))
	keep := int(c.LocalHours * 3600 / c.SegmentSec)
	a = append(a, "-f", "dash", "-ldash", "1", "-streaming", "1", "-seg_duration", fmt.Sprint(c.SegmentSec),
		"-frag_type", "duration", "-frag_duration", fmt.Sprint(c.PartSec), "-window_size", "15", "-extra_window_size", strconv.Itoa(keep),
		"-use_template", "1", "-use_timeline", "0", "-write_prft", "1", "-target_latency", fmt.Sprint(c.SegmentSec*1.5),
		"-utc_timing_url", "/iptv/time", "-adaptation_sets", "id=0,streams=v id=1,streams=a",
		"-init_seg_name", "init-$RepresentationID$.m4s", "-media_seg_name", "chunk-$RepresentationID$-$Number%06d$.m4s",
		"-format_options", "movflags=cmaf", filepath.Join(runDir, "manifest.mpd"))
	// Thumbnail sprites are built from finished segments by the DVR (see sprites in dvr.go):
	// a slow image output inside this process would starve the live audio path.
	return a
}

type probeInfo struct {
	HasVideo, HasAudio bool
	Duration           float64
}

func probe(src string) probeInfo {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	args := []string{"-v", "error", "-show_entries", "stream=codec_type:format=duration", "-of", "json"}
	if strings.HasPrefix(src, "rtmp") || strings.HasPrefix(src, "srt") {
		args = append(args, "-rw_timeout", "5000000")
	}
	out, err := exec.CommandContext(ctx, "ffprobe", append(args, src)...).Output()
	var pi probeInfo
	if err != nil {
		return pi
	}
	var r struct {
		Streams []struct{ CodecType string `json:"codec_type"` } `json:"streams"`
		Format  struct{ Duration string `json:"duration"` }     `json:"format"`
	}
	json.Unmarshal(out, &r)
	for _, s := range r.Streams {
		pi.HasVideo = pi.HasVideo || s.CodecType == "video"
		pi.HasAudio = pi.HasAudio || s.CodecType == "audio"
	}
	pi.Duration, _ = strconv.ParseFloat(r.Format.Duration, 64)
	return pi
}

func probeDuration(src string) float64 { return probe(src).Duration }

func esc(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `:`, `\:`, `'`, `\'`, `%`, `\%`, `,`, `\,`)
	return r.Replace(s)
}

// decoderArgs: any source -> canvas-size yuv420p frames on stdout + 48k stereo PCM on fd 3.
func decoderArgs(c *Config, src string, offset float64, info probeInfo, label string) []string {
	W, H, fps := c.Canvas[0], c.Canvas[1], c.FPS
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	norm := fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=%s,fps=%d,format=yuv420p", W, H, W, H, c.Brand.BG, fps)
	font := esc(c.Font)
	// Loudness: EBU R128 at -16 LUFS (streaming), true peak -1.5 dBTP, then a limiter that
	// catches sudden spikes (loud promos, mic bumps) before they reach viewers.
	loud := "aresample=48000:async=1,loudnorm=I=-16:TP=-1.5:LRA=11,alimiter=limit=0.84:attack=5:release=50,aresample=48000"
	var fc string
	switch {
	case src == "slate":
		if c.Slate != "" {
			a = append(a, "-loop", "1", "-framerate", strconv.Itoa(fps), "-i", c.Slate)
		} else {
			a = append(a, "-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:r=%d", c.Brand.BG, W, H, fps))
		}
		a = append(a, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
		fc = fmt.Sprintf("[0:v]%s,drawtext=fontfile='%s':text='%s':fontcolor=%s:fontsize=%d:x=(w-tw)/2:y=h*0.42,"+
			"drawtext=fontfile='%s':text='%s':fontcolor=white:fontsize=%d:x=(w-tw)/2:y=h*0.55[v];[1:a]anull[a]",
			norm, font, esc(label), c.Brand.Accent, H/12, font, esc(c.Brand.Slate), H/22)
	case !info.HasVideo && info.HasAudio:
		// audio-only feed (radio): branded picture with a live waveform
		if offset > 0 {
			a = append(a, "-ss", fmt.Sprint(offset))
		}
		a = append(a, "-i", src, "-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:r=%d", c.Brand.BG, W, H, fps))
		fc = fmt.Sprintf("[0:a]%s,asplit[a][aw];[aw]showwaves=s=%dx%d:mode=cline:rate=%d:colors=%s[w];"+
			"[1:v][w]overlay=(W-w)/2:H*0.55:shortest=1,drawtext=fontfile='%s':text='%s':fontcolor=%s:fontsize=%d:x=(w-tw)/2:y=h*0.25,"+
			"drawtext=fontfile='%s':text='● LIVE':fontcolor=0xe4572e:fontsize=%d:x=(w-tw)/2:y=h*0.40,format=yuv420p[v]",
			loud, W*3/4, H/4, fps, c.Brand.Accent, font, esc(label), c.Brand.Accent, H/10, font, H/22)
	default:
		if offset > 0 {
			a = append(a, "-ss", fmt.Sprintf("%.3f", offset))
		}
		if strings.HasPrefix(src, "rtmp") || strings.HasPrefix(src, "srt") {
			a = append(a, "-rw_timeout", "5000000", "-fflags", "nobuffer")
		}
		a = append(a, "-i", src)
		if info.HasAudio {
			fc = fmt.Sprintf("[0:v]%s[v];[0:a]%s[a]", norm, loud)
		} else {
			a = append(a, "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo")
			fc = fmt.Sprintf("[0:v]%s[v];[1:a]anull[a]", norm)
		}
	}
	a = append(a, "-filter_complex", fc,
		"-map", "[v]", "-f", "rawvideo", "-pix_fmt", "yuv420p", "pipe:1",
		"-map", "[a]", "-f", "s16le", "-ar", "48000", "-ac", "2", "pipe:3")
	return a
}
