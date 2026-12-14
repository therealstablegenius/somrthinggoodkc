"""Semantic search + AI concierge. Every guide entry and every ~30 s of live transcript is
embedded (pgvector, or in-memory when no database) so viewers can ask in plain words and jump
to the exact moment. The concierge builds a personal "virtual channel" from catch-up segments."""
import math
import threading
import time

from .clients import embed, headend, ollama_generate, parse_json, log
from .config import Config as C


class Store:
    def __init__(self):
        self.lock = threading.Lock()
        self.mem = []  # (doc dict, vector)
        self.db = None
        self.keys = set()
        if C.database_url:
            try:
                import psycopg
                self.db = psycopg.connect(C.database_url, autocommit=True)
                self.db.execute("CREATE EXTENSION IF NOT EXISTS vector")
            except Exception as e:
                log.warning("pgvector unavailable, using memory: %s", e)
                self.db = None
        self.dim = None

    def _ensure(self, dim):
        if self.db is None or self.dim:
            return
        self.dim = dim
        self.db.execute(f"""CREATE TABLE IF NOT EXISTS sg_docs (key text PRIMARY KEY, kind text, channel text,
            start_ms bigint, end_ms bigint, title text, body text, embedding vector({dim}))""")
        self.db.execute("CREATE INDEX IF NOT EXISTS sg_docs_vec ON sg_docs USING hnsw (embedding vector_cosine_ops)")

    def add(self, docs):
        docs = [d for d in docs if d["key"] not in self.keys]
        if not docs:
            return 0
        vecs = embed([f"{d['title']}. {d['body']}"[:2000] for d in docs])
        with self.lock:
            for d, v in zip(docs, vecs):
                self.keys.add(d["key"])
                if self.db is not None:
                    self._ensure(len(v))
                    self.db.execute("""INSERT INTO sg_docs (key,kind,channel,start_ms,end_ms,title,body,embedding)
                        VALUES (%s,%s,%s,%s,%s,%s,%s,%s::vector) ON CONFLICT (key) DO NOTHING""",
                                    (d["key"], d["kind"], d["channel"], d["startMs"], d["endMs"], d["title"], d["body"], str(v)))
                else:
                    self.mem.append((d, v))
            cut = (time.time() - 8 * 86400) * 1000
            self.mem = [x for x in self.mem if x[0]["endMs"] > cut]
        return len(docs)

    def search(self, q, k=10):
        v = embed([q])[0]
        if self.db is not None and self.dim:
            rows = self.db.execute("""SELECT kind,channel,start_ms,end_ms,title,body, 1-(embedding <=> %s::vector) AS score
                FROM sg_docs ORDER BY embedding <=> %s::vector LIMIT %s""", (str(v), str(v), k)).fetchall()
            return [{"kind": r[0], "channel": r[1], "startMs": r[2], "endMs": r[3], "title": r[4], "text": r[5], "score": round(r[6], 3)} for r in rows]
        def cos(a, b):
            n = math.sqrt(sum(x * x for x in a)) * math.sqrt(sum(x * x for x in b))
            return sum(x * y for x, y in zip(a, b)) / n if n else 0
        with self.lock:
            scored = sorted(((cos(v, vec), d) for d, vec in self.mem), key=lambda x: -x[0])[:k]
        return [{**{k2: d[k2] for k2 in ("kind", "channel", "startMs", "endMs", "title")}, "text": d["body"], "score": round(s, 3)} for s, d in scored]


STORE = None
_tx = {}  # channel -> pending transcript lines


def store():
    global STORE
    if STORE is None:
        STORE = Store()
    return STORE


def on_caption(channel, cue):
    """Group finished caption lines into ~30 s transcript chunks and index them."""
    buf = _tx.setdefault(channel, [])
    buf.append(cue)
    if buf[-1]["endMs"] - buf[0]["startMs"] >= 30000:
        doc = {"key": f"tx:{channel}:{buf[0]['startMs']}", "kind": "transcript", "channel": channel, "startMs": buf[0]["startMs"],
               "endMs": buf[-1]["endMs"], "title": "Live transcript", "body": " ".join(c["text"] for c in buf)}
        _tx[channel] = []
        threading.Thread(target=lambda: store().add([doc]), daemon=True).start()


def index_epg():
    progs = headend("GET", "/epg/all") or []
    docs = []
    for p in progs:
        start = int(_ts(p["start"]) * 1000)
        docs.append({"key": f"epg:{p['ch']}:{start}", "kind": "programme", "channel": p["ch"], "startMs": start,
                     "endMs": int(_ts(p["stop"]) * 1000), "title": p.get("title", ""), "body": " ".join(filter(None, [p.get("desc"), p.get("cat")]))})
    n = store().add(docs)
    if n:
        log.info("indexed %d guide entries", n)


def _ts(s):
    from datetime import datetime
    return datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp()


def answer(q):
    """Search results shaped for the player: live now, upcoming, or a catch-up timestamp."""
    now = time.time() * 1000
    out = []
    for r in store().search(q, 12):
        if r["kind"] == "transcript":
            r["action"] = "catchup"
            r["at"] = r["startMs"]
        elif r["startMs"] <= now < r["endMs"]:
            r["action"] = "live"
        elif r["startMs"] > now:
            r["action"] = "upcoming"
        else:
            r["action"] = "catchup"
            r["at"] = r["startMs"]
        out.append(r)
    return out


def cowatch(user, history):
    """Collaborative filtering (item-item): titles watched by people who watched what this viewer watched."""
    if not C.database_url or not user:
        return {}
    try:
        import psycopg
        with psycopg.connect(C.database_url) as db:
            rows = db.execute("""SELECT w2.title, count(*) FROM watch_events w1 JOIN watch_events w2
                ON w1.user_id <> w2.user_id AND w1.title = w2.title
                WHERE w1.user_id = %s GROUP BY w2.title ORDER BY 2 DESC LIMIT 40""", (user,)).fetchall()
        return {t: c for t, c in rows}
    except Exception as e:
        log.warning("cowatch: %s", e)
        return {}


def concierge(mood, user=None, history=None):
    """Build a personal virtual channel: semantic candidates + co-watch boost, ordered by the LLM."""
    cands = [r for r in store().search(mood, 30) if r["endMs"] < time.time() * 1000 - 60000]
    boost = cowatch(user, history or [])
    for c in cands:
        c["score"] += 0.05 * min(boost.get(c["title"], 0), 4)
    cands.sort(key=lambda c: -c["score"])
    cands = cands[:15]
    if not cands:
        return {"name": "Something Good Mix", "items": []}
    listing = "\n".join(f"{i}. [{c['channel']}] {c['title']}: {c['text'][:160]}" for i, c in enumerate(cands))
    reply = ollama_generate(
        f"A viewer asked for: \"{mood}\". From these catch-up clips, pick 4-8 that fit, in a good viewing order, and name the channel "
        f"(3-5 words). Reply as JSON: {{\"name\": \"...\", \"picks\": [indexes]}}.\n\n{listing}", fmt="json")
    j = parse_json(reply) or {}
    picks = [i for i in j.get("picks", []) if isinstance(i, int) and 0 <= i < len(cands)] or list(range(min(6, len(cands))))
    items = []
    for i in picks:
        c = cands[i]
        pad = 60000 if c["kind"] == "transcript" else 0
        items.append({"channel": c["channel"], "startMs": c["startMs"] - pad, "endMs": c["endMs"] + pad, "title": c["title"], "why": c["text"][:140]})
    return {"name": str(j.get("name") or "Your Something Good Mix")[:60], "items": items}
