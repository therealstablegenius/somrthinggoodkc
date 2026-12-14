"""Video intelligence on the DVR: break/intro/chapter markers (black + silence + scene cuts),
VLM highlight detection with vertical 9:16 clips, EPG auto-repair, chat moderation, and
offline super-resolution of legacy masters."""
import base64
import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
import time
from pathlib import Path

from .clients import headend, ollama_generate, parse_json, ledger, log
from .config import Config as C


def dvr_url(ch, start_s, end_s):
    return f"{C.headend}/dvr/{ch}/dvr.m3u8?start={int(start_s)}&end={int(end_s)}"


# ---------- markers ----------

def detect(src, seconds=None, headers=None):
    """Run FFmpeg detectors; returns (black, silence, scenes) as lists of (start, end) / times, in media seconds."""
    cmd = ["ffmpeg", "-hide_banner", "-nostats"]
    if headers:
        cmd += ["-headers", headers]
    cmd += ["-i", src]
    if seconds:
        cmd += ["-t", str(seconds)]
    cmd += ["-vf", "blackdetect=d=0.3:pix_th=0.10,scdet=threshold=12", "-af", "silencedetect=n=-45dB:d=0.3", "-f", "null", "-"]
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=900)
    err = p.stderr
    black = [(float(a), float(b)) for a, b in re.findall(r"black_start:([\d.]+) black_end:([\d.]+)", err)]
    s_start = [float(x) for x in re.findall(r"silence_start: ([\d.]+)", err)]
    s_end = [float(x) for x in re.findall(r"silence_end: ([\d.]+)", err)]
    silence = list(zip(s_start, s_end))
    scenes = [float(x) for x in re.findall(r"lavfi\.scd\.time: ([\d.]+)", err)]
    return black, silence, scenes


def breaks(black, silence):
    """A break is where a black frame and silence overlap (classic ad/bumper boundary)."""
    out = []
    for a0, a1 in black:
        for b0, b1 in silence:
            lo, hi = max(a0, b0), min(a1, b1)
            if hi - lo >= 0.2:
                out.append(round((lo + hi) / 2, 2))
    return sorted(set(out))


def classify(bks, programme_starts=(), total=None):
    """Turn break points into markers: runs of 10-130 s spots between breaks are commercials;
    the first break 15-120 s after a programme starts closes its intro; the rest are chapters."""
    marks = []
    spans = list(zip(bks, bks[1:]))
    run = []
    for a, b in spans:
        if 10 <= b - a <= 130:
            run.append((a, b))
        else:
            if len(run) >= 2:
                marks.append({"kind": "commercial", "start": run[0][0], "end": run[-1][1], "label": "Commercial break"})
            run = []
    if len(run) >= 2:
        marks.append({"kind": "commercial", "start": run[0][0], "end": run[-1][1], "label": "Commercial break"})
    for ps in programme_starts:
        nxt = [b for b in bks if 15 <= b - ps <= 120]
        if nxt:
            marks.append({"kind": "intro", "start": ps, "end": nxt[0], "label": "Intro"})
    covered = [(m["start"], m["end"]) for m in marks]
    for b in bks:
        if not any(a - 1 <= b <= z + 1 for a, z in covered):
            marks.append({"kind": "chapter", "start": b, "end": b, "label": "Chapter"})
    return marks


def markers_job(channels, programme_starts_fn=None):
    end = time.time() - 30
    start = end - C.markers_every * 60 - 60
    for ch in channels:
        try:
            black, silence, _ = detect(dvr_url(ch, start, end))
            pstarts = [p - start for p in (programme_starts_fn(ch, start, end) if programme_starts_fn else [])]
            for m in classify(breaks(black, silence), pstarts):
                headend("POST", "/ai/markers", {"channel": ch, "kind": m["kind"], "label": m["label"],
                                                "startMs": int((start + m["start"]) * 1000), "endMs": int((start + m["end"]) * 1000)})
        except Exception as e:
            log.warning("[%s] markers: %s", ch, e)


# ---------- highlights ----------

def frames(src, every=10, width=512):
    with tempfile.TemporaryDirectory() as d:
        subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", "-i", src, "-vf", f"fps=1/{every},scale={width}:-2",
                        "-q:v", "4", f"{d}/f%04d.jpg"], timeout=900, check=False)
        return [(i * every, Path(d, f).read_bytes()) for i, f in enumerate(sorted(os.listdir(d)))]


def score_frame(jpg):
    reply = ollama_generate(
        "You are a TV producer picking highlight moments. Rate this frame 0-10 for how exciting, high-action or newsworthy it is "
        "(big reactions, a finished dish reveal, breaking-news banner, crowd moment). Reply as JSON {\"score\": n, \"label\": \"3-6 words\"}.",
        model=C.vlm, images=[base64.b64encode(jpg).decode()], fmt="json", timeout=90)
    j = parse_json(reply) or {}
    try:
        return float(j.get("score", 0)), str(j.get("label", ""))[:60]
    except (TypeError, ValueError):
        return 0.0, ""


def highlights_job(channels, threshold=7.0):
    end = time.time() - 30
    start = end - C.highlights_every * 60
    out_dir = Path(C.data, "highlights")
    out_dir.mkdir(parents=True, exist_ok=True)
    for ch in channels:
        try:
            src = dvr_url(ch, start, end)
            best = max(((score_frame(j), t) for t, j in frames(src)), default=None, key=lambda x: x[0][0])
            if not best or best[0][0] < threshold:
                continue
            (score, label), t = best
            wall = int((start + t) * 1000)
            name = f"{ch}-{wall}"
            # vertical 9:16 clip, 20 s around the moment
            subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-ss", str(max(0, t - 8)), "-i", src, "-t", "20",
                            "-vf", "crop=ih*9/16:ih,scale=720:1280", "-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
                            "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", str(out_dir / f"{name}.mp4")], timeout=300, check=True)
            subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-ss", str(t), "-i", src, "-frames:v", "1",
                            "-vf", "scale=480:-2", str(out_dir / f"{name}.jpg")], timeout=120, check=False)
            headend("POST", "/ai/highlights", {"channel": ch, "wallMs": wall, "label": label, "score": score,
                                               "clip": f"/iptv/media/highlights/{name}.mp4", "thumb": f"/iptv/media/highlights/{name}.jpg"})
            ledger(ch, "highlight.created", f"{label} (score {score})", "AI selection via " + C.vlm)
        except Exception as e:
            log.warning("[%s] highlights: %s", ch, e)


# ---------- EPG auto-repair ----------

def needs_fix(p):
    t = p.get("title", "")
    return p.get("src") == "xmltv" and (
        t.isupper() or re.search(r"\bS\d{1,2}E\d{1,3}\b|\(\d{4}\)\s*$|&amp;|\s{2,}|^\W|\bNEW\b", t) or not p.get("cat"))


def epgfix_job():
    cache_path = Path(C.data, "epgfix-cache.json")
    cache = json.loads(cache_path.read_text()) if cache_path.exists() else {}
    progs = [p for p in (headend("GET", "/epg/all") or []) if needs_fix(p)][:60]
    fixes = []
    for p in progs:
        h = hashlib.sha1((p["title"] + "|" + (p.get("desc") or "")).encode()).hexdigest()
        fix = cache.get(h)
        if not fix:
            reply = ollama_generate(
                "Clean up this TV guide entry. Fix capitalization, remove episode codes, years and junk from the title "
                "(keep the real show name), and infer one genre from: News, Talk, Cooking, Food, Music, Sports, Kids, Documentary, "
                "Comedy, Drama, Movie, Religion, Lifestyle, Reality. Do not invent facts. "
                f"Reply as JSON {{\"title\":\"\",\"category\":\"\"}}.\n\nTitle: {p['title']}\nDescription: {(p.get('desc') or '')[:400]}", fmt="json")
            j = parse_json(reply) or {}
            fix = {"title": str(j.get("title") or "").strip()[:120], "category": str(j.get("category") or "").strip()[:30]}
            cache[h] = fix
        if fix["title"] and (fix["title"] != p["title"] or fix["category"]):
            from datetime import datetime
            start = int(datetime.fromisoformat(p["start"].replace("Z", "+00:00")).timestamp())
            fixes.append({"ch": p["ch"], "start": start, "was": p["title"], "title": fix["title"], "category": fix["category"], "model": C.llm})
    cache_path.write_text(json.dumps(cache))
    if fixes:
        headend("POST", "/ai/epgfix", fixes)
        log.info("epg: repaired %d entries", len(fixes))


# ---------- moderation ----------

def moderate(text):
    """Llama Guard via Ollama: returns (allowed, category)."""
    from .clients import http_json
    try:
        r = http_json("POST", C.ollama + "/api/chat", {"model": C.guard, "stream": False,
                                                       "messages": [{"role": "user", "content": text[:1000]}]}, timeout=8)
        out = ((r or {}).get("message") or {}).get("content", "").strip().lower()
    except Exception as e:
        log.warning("moderation unavailable: %s", e)
        return False, "unavailable"
    if out.startswith("safe"):
        return True, ""
    cat = out.split("\n", 1)[1].strip() if "\n" in out else "unsafe"
    return False, cat


# ---------- super-resolution (offline, GPU) ----------

def upscale_job():
    """Upscale legacy masters (< 1080p) 2x with Real-ESRGAN (ncnn-vulkan). Originals are kept in ./originals."""
    exe = shutil.which("realesrgan-ncnn-vulkan")
    if not exe or not C.upscale_dirs:
        return
    for d in C.upscale_dirs:
        for f in sorted(Path(d).glob("*")):
            if f.suffix.lower() not in (".mp4", ".mov", ".mkv") or ".upscaled" in f.stem:
                continue
            h = subprocess.run(["ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=height,r_frame_rate",
                                "-of", "json", str(f)], capture_output=True, text=True)
            info = (json.loads(h.stdout or "{}").get("streams") or [{}])[0]
            if int(info.get("height") or 9999) >= 1080:
                continue
            fps = info.get("r_frame_rate", "30/1")
            with tempfile.TemporaryDirectory() as t:
                Path(t, "in").mkdir()
                Path(t, "out").mkdir()
                subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", "-i", str(f), "-qscale:v", "1", f"{t}/in/%08d.jpg"], check=True)
                subprocess.run([exe, "-i", f"{t}/in", "-o", f"{t}/out", "-n", "realesr-animevideov3", "-s", "2", "-f", "jpg"], check=True)
                out = f.with_name(f.stem + ".upscaled.mp4")
                subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-framerate", fps, "-i", f"{t}/out/%08d.jpg",
                                "-i", str(f), "-map", "0:v", "-map", "1:a?", "-c:v", "libx264", "-preset", "slow", "-crf", "18",
                                "-pix_fmt", "yuv420p", "-c:a", "copy", str(out)], check=True)
            (f.parent / "originals").mkdir(exist_ok=True)
            f.rename(f.parent / "originals" / f.name)
            ledger("library", "media.upscaled", f"{f.name} -> {out.name} (Real-ESRGAN 2x)", "automated")
            log.info("upscaled %s", f.name)
