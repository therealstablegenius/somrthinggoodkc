"""Small HTTP clients: headend, Ollama, AXIOM0. Standard library only."""
import json
import logging
import time
import urllib.request
from datetime import datetime, timezone

from .config import Config as C

log = logging.getLogger("sgai")


def http_json(method, url, body=None, headers=None, timeout=60):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json", **(headers or {})})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        raw = r.read()
        return json.loads(raw) if raw else None


def headend(method, path, body=None, timeout=30):
    return http_json(method, C.headend + path, body, {"Authorization": "Bearer " + C.ai_key}, timeout)


def ollama_generate(prompt, model=None, images=None, fmt=None, temperature=0.2, timeout=120):
    body = {"model": model or C.llm, "prompt": prompt, "stream": False, "options": {"temperature": temperature}}
    if images:
        body["images"] = images
    if fmt:
        body["format"] = fmt
    r = http_json("POST", C.ollama + "/api/generate", body, timeout=timeout)
    return (r or {}).get("response", "").strip()


def embed(texts):
    """Vectors for a list of texts. Ollama by default; OpenAI text-embedding-3-small if a key is set."""
    if not texts:
        return []
    if C.openai_key:
        r = http_json("POST", "https://api.openai.com/v1/embeddings", {"model": "text-embedding-3-small", "input": texts},
                      {"Authorization": "Bearer " + C.openai_key})
        return [d["embedding"] for d in r["data"]]
    out = []
    for t in texts:
        r = http_json("POST", C.ollama + "/api/embeddings", {"model": C.embed_model, "prompt": t})
        out.append(r["embedding"])
    return out


def ledger(channel, category, summary, confidence):
    """Record an automated decision in AXIOM0 (signed, hash-chained). Logged locally if AXIOM0 isn't set."""
    if not C.axiom0_url:
        log.info("[ledger] %s %s: %s", channel, category, summary)
        return
    now = datetime.now(timezone.utc)
    try:
        http_json("POST", C.axiom0_url + "/v1/occurrences", {
            "external_id": f"iptv-ai-{channel}-{category}-{time.time_ns()}", "event_at": now.isoformat(timespec="seconds"),
            "area": "iptv:" + channel, "category": category, "summary": summary[:500], "source_label": "iptv-ai",
            "source_url": "local://ai/" + channel, "confidence_note": confidence}, {"X-Axiom0-Key": C.axiom0_key}, timeout=10)
    except Exception as e:  # never let the ledger stop the broadcast
        log.warning("ledger: %s", e)


def parse_json(text):
    """Pull the first JSON object/array out of a model reply."""
    s = text.strip()
    for open_, close in (("{", "}"), ("[", "]")):
        a, b = s.find(open_), s.rfind(close)
        if a >= 0 and b > a:
            try:
                return json.loads(s[a:b + 1])
            except ValueError:
                continue
    return None
