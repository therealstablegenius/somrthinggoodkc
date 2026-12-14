"""HTTP API + background jobs. Run: python -m sgai.server"""
import hmac
import json
import logging
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from . import search, video
from .captions import Captioner
from .clients import headend, ledger, log
from .config import Config as C

STATE = {"started": time.time(), "jobs": {}}


def every(name, minutes, fn):
    def loop():
        while True:
            try:
                fn()
                STATE["jobs"][name] = {"ok": True, "at": int(time.time())}
            except Exception as e:
                STATE["jobs"][name] = {"ok": False, "at": int(time.time()), "error": str(e)[:200]}
                log.warning("%s: %s", name, e)
            time.sleep(minutes * 60)
    threading.Thread(target=loop, daemon=True, name=name).start()


def channel_ids():
    if C.channels:
        return C.channels
    try:
        return list((headend("GET", "/status") or {}).keys())
    except Exception:
        return []


def programme_starts(ch, a, b):
    try:
        progs = headend("GET", "/epg/all") or []
    except Exception:
        return []
    from datetime import datetime
    out = []
    for p in progs:
        if p["ch"] == ch:
            t = datetime.fromisoformat(p["start"].replace("Z", "+00:00")).timestamp()
            if a <= t <= b:
                out.append(t)
    return out


class H(BaseHTTPRequestHandler):
    def _auth(self):
        tok = self.headers.get("Authorization", "").removeprefix("Bearer ")
        return bool(C.api_key) and hmac.compare_digest(tok, C.api_key)

    def _send(self, code, obj):
        b = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def log_message(self, *a):
        pass

    def do_GET(self):
        if self.path == "/health":
            return self._send(200, {"ok": True})
        if not self._auth():
            return self._send(401, {"error": "unauthorized"})
        if self.path == "/status":
            return self._send(200, {**STATE, "asr": C.asr, "llm": C.llm, "vlm": C.vlm, "embed": C.embed_model})
        self._send(404, {"error": "not found"})

    def do_POST(self):
        if not self._auth():
            return self._send(401, {"error": "unauthorized"})
        n = int(self.headers.get("Content-Length") or 0)
        try:
            body = json.loads(self.rfile.read(min(n, 1 << 16)) or b"{}")
        except ValueError:
            return self._send(400, {"error": "bad json"})
        try:
            if self.path == "/search":
                return self._send(200, {"results": search.answer(str(body.get("q", ""))[:300])})
            if self.path == "/concierge":
                return self._send(200, search.concierge(str(body.get("mood", ""))[:300], body.get("user"), body.get("history")))
            if self.path == "/moderate":
                ok, cat = video.moderate(str(body.get("text", "")))
                if not ok:
                    ledger(body.get("channel", "chat"), "chat.moderated", f"blocked ({cat})", "AI classifier " + C.guard)
                return self._send(200, {"allowed": ok, "category": cat})
        except Exception as e:
            log.warning("%s: %s", self.path, e)
            return self._send(502, {"error": "ai backend unavailable"})
        self._send(404, {"error": "not found"})


def main():
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(name)s %(message)s")
    chans = channel_ids()
    if C.asr != "off":
        for ch in chans:
            c = Captioner(ch)
            c.on_line = search.on_caption
            c.start()
    every("epg-index", 10, search.index_epg)
    every("epg-repair", C.epgfix_every, video.epgfix_job)
    every("markers", C.markers_every, lambda: video.markers_job(chans, programme_starts))
    every("highlights", C.highlights_every, lambda: video.highlights_job(chans))
    every("upscale", 360, video.upscale_job)
    host, port = C.listen.rsplit(":", 1)
    log.info("AI service on %s for channels %s (asr=%s, llm=%s)", C.listen, chans, C.asr, C.llm)
    ThreadingHTTPServer((host, int(port)), H).serve_forever()


if __name__ == "__main__":
    main()
