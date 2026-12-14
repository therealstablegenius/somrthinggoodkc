"""Live captions: on-air audio tap -> streaming ASR -> captions in < 1.5 s (SSE) and
segmented WebVTT in the manifests; finished lines are translated for extra subtitle tracks."""
import json
import logging
import threading
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor

from .clients import headend, ollama_generate, log
from .config import Config as C

LANG_NAMES = {"en": "English", "es": "Spanish", "fr": "French", "pt": "Portuguese", "ar": "Arabic", "zh": "Chinese",
              "vi": "Vietnamese", "sw": "Swahili", "de": "German", "ht": "Haitian Creole"}
SR = 16000
BPS = SR * 2  # bytes per second, s16 mono


class LocalAgreement:
    """LocalAgreement-2 streaming policy: a word is committed once two consecutive
    transcriptions of the growing buffer agree on it. Words are (start_ms, end_ms, text)."""

    def __init__(self):
        self.committed = []
        self.prev = []

    @staticmethod
    def _norm(w):
        return "".join(ch for ch in w.lower() if ch.isalnum())

    def update(self, words):
        last = self.committed[-1][1] if self.committed else -1
        hyp = [w for w in words if w[0] >= last - 50]
        new = []
        for a, b in zip(self.prev, hyp):
            if self._norm(a[2]) != self._norm(b[2]):
                break
            new.append(b)
        self.committed.extend(new)
        self.prev = hyp[len(new):]
        return new, self.prev  # newly committed, still-tentative

    def pop_line(self, force=False, now_ms=None):
        """Return a finished caption line (sentence end, length, or age) and remove it."""
        if not self.committed:
            return None
        words = self.committed
        cut = None
        for i, w in enumerate(words):
            if w[2].rstrip().endswith((".", "?", "!")) or i >= 11:
                cut = i + 1
                break
        if cut is None and (force or (now_ms and now_ms - words[0][0] > 3500)):
            cut = len(words)
        if not cut:
            return None
        line, self.committed = words[:cut], words[cut:]
        return {"startMs": line[0][0], "endMs": max(line[-1][1], line[0][0] + 800), "text": " ".join(w[2].strip() for w in line).strip()}


class Captioner(threading.Thread):
    def __init__(self, channel):
        super().__init__(daemon=True, name="captions-" + channel)
        self.ch = channel
        self.pool = ThreadPoolExecutor(2)
        self.on_line = None  # hook for transcript indexing

    def post(self, lang, cues, final):
        try:
            headend("POST", "/ai/cues", {"channel": self.ch, "lang": lang, "cues": cues, "final": final}, timeout=5)
        except Exception as e:
            log.warning("[%s] post cues: %s", self.ch, e)

    def line_done(self, cue):
        self.post(C.spoken, [cue], True)
        for lang in C.translate_to:
            if lang != C.spoken:
                self.pool.submit(self.translate, cue, lang)
        if self.on_line:
            self.on_line(self.ch, cue)

    def translate(self, cue, lang):
        name = LANG_NAMES.get(lang, lang)
        try:
            t = ollama_generate(f"Translate this live TV caption into {name}. Reply with only the translation, no notes.\n\n{cue['text']}", timeout=20)
        except Exception as e:
            log.warning("[%s] translate %s: %s", self.ch, lang, e)
            return
        if t:
            self.post(lang, [{**cue, "text": t.strip().strip('"')}], True)

    def stream(self):
        req = urllib.request.Request(f"{C.headend}/tap/{self.ch}", headers={"Authorization": "Bearer " + C.ai_key})
        r = urllib.request.urlopen(req, timeout=30)
        t0 = int(r.headers.get("X-Wall-Clock-Ms") or time.time() * 1000)
        return r, t0

    def run(self):
        while True:
            try:
                if C.asr == "deepgram":
                    self.run_deepgram()
                else:
                    self.run_whisper()
            except Exception as e:
                log.warning("[%s] captions restarting: %s", self.ch, e)
                time.sleep(3)

    def run_whisper(self):
        import numpy as np
        from faster_whisper import WhisperModel  # optional dependency
        device = C.whisper_device
        model = WhisperModel(C.whisper_model, device=device, compute_type="int8_float16" if device == "cuda" else "int8")
        r, t0 = self.stream()
        buf = np.zeros(0, dtype=np.float32)
        buf_start = t0  # wall ms of buf[0]
        got = 0
        la = LocalAgreement()
        step = int(0.8 * BPS)
        while True:
            raw = r.read(step)
            if not raw:
                raise IOError("tap closed")
            got += len(raw)
            buf = np.concatenate([buf, np.frombuffer(raw, dtype=np.int16).astype(np.float32) / 32768.0])
            segs, _ = model.transcribe(buf, language=C.spoken, beam_size=1, word_timestamps=True, vad_filter=True,
                                       condition_on_previous_text=False)
            words = [(buf_start + int(w.start * 1000), buf_start + int(w.end * 1000), w.word) for s in segs for w in (s.words or [])]
            _, tentative = la.update(words)
            now = buf_start + int(len(buf) / SR * 1000)
            while (line := la.pop_line(now_ms=now)):
                self.line_done(line)
            interim = " ".join(w[2].strip() for w in la.committed + tentative).strip()
            if interim:
                self.post(C.spoken, [{"startMs": (la.committed or tentative)[0][0], "endMs": now, "text": interim}], False)
            # keep at most ~8 s, never cutting into uncommitted speech
            keep_from = la.committed[0][0] if la.committed else (tentative[0][0] if tentative else now - 1000)
            keep_from = max(keep_from, now - 8000)
            drop = int((keep_from - buf_start) / 1000 * SR)
            if drop > 0:
                buf, buf_start = buf[drop:], buf_start + int(drop / SR * 1000)

    def run_deepgram(self):
        import asyncio
        import websockets  # optional dependency
        r, t0 = self.stream()

        async def go():
            url = f"wss://api.deepgram.com/v1/listen?model=nova-2&language={C.spoken}&encoding=linear16&sample_rate={SR}&interim_results=true&punctuate=true&smart_format=true"
            async with websockets.connect(url, additional_headers={"Authorization": "Token " + C.deepgram_key}) as ws:
                async def pump():
                    loop = asyncio.get_running_loop()
                    while True:
                        chunk = await loop.run_in_executor(None, r.read, BPS // 10)
                        if not chunk:
                            break
                        await ws.send(chunk)
                asyncio.create_task(pump())
                async for msg in ws:
                    m = json.loads(msg)
                    alt = (m.get("channel") or {}).get("alternatives") or [{}]
                    text = alt[0].get("transcript", "").strip()
                    if not text:
                        continue
                    a = t0 + int(m.get("start", 0) * 1000)
                    cue = {"startMs": a, "endMs": a + int(m.get("duration", 1) * 1000), "text": text}
                    if m.get("is_final"):
                        self.line_done(cue)
                    else:
                        self.post(C.spoken, [cue], False)
        asyncio.run(go())
