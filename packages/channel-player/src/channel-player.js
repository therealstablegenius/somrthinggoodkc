/*!
 * channel-player — a drop-in 24/7 "live TV channel" player.
 * Plays a lineup of YouTube videos, MP4/WebM files and HLS streams on one shared clock, so every
 * viewer sees the same thing at the same moment, like a broadcast channel. No build step, no dependencies.
 *
 *   <script type="module" src="channel-player.js"></script>
 *   <channel-player src="/api/tv"></channel-player>
 *
 * MIT License · therealstablegenius
 */

const YT_API = 'https://www.youtube.com/iframe_api';
const HLS_JS = 'https://cdn.jsdelivr.net/npm/hls.js@1.5.20/dist/hls.min.js';
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const fmt = s => { s = Math.max(0, Math.round(s)); const h = Math.floor(s / 3600), m = Math.floor(s % 3600 / 60), x = s % 60; return h ? `${h}:${String(m).padStart(2, '0')}:${String(x).padStart(2, '0')}` : `${m}:${String(x).padStart(2, '0')}`; };
const once = new Map();
const load = src => once.get(src) || once.set(src, new Promise((res, rej) => { const s = document.createElement('script'); s.src = src; s.async = true; s.onload = res; s.onerror = rej; document.head.append(s); })).get(src);

/** Same seed → same order for everyone. */
export function shuffle(items, seed) {
  const a = [...items]; let s = (seed >>> 0) || 1; const r = () => (s = (s * 1664525 + 1013904223) >>> 0) / 2 ** 32;
  for (let i = a.length - 1; i > 0; i--) { const j = Math.floor(r() * (i + 1)); [a[i], a[j]] = [a[j], a[i]]; }
  return a;
}
/** Spread `primary` items evenly through `filler` items. */
export function mix(primary, filler) {
  if (!filler.length) return primary; if (!primary.length) return filler;
  const out = [], k = Math.max(1, Math.round(filler.length / primary.length)); let j = 0;
  primary.forEach(p => { out.push(p); for (let n = 0; n < k && j < filler.length; n++) out.push(filler[j++]); });
  while (j < filler.length) out.push(filler[j++]);
  return out;
}
/** Where a looping lineup is at time `at`: { index, offset, total }. */
export function positionAt(list, epochMs, at = Date.now()) {
  const total = list.reduce((a, x) => a + x.dur, 0); if (!total) return null;
  let t = ((at - epochMs) / 1000) % total; if (t < 0) t += total;
  for (let i = 0; i < list.length; i++) { if (t < list[i].dur) return { index: i, offset: t, total }; t -= list[i].dur; }
  return { index: 0, offset: 0, total };
}
/** Normalize one lineup entry. Accepts {id} (YouTube), {youtube}, {url} (mp4/webm/m3u8), {hls}. */
export function normalize(x) {
  const known = Number(x.dur || x.duration) > 0;
  const v = { ...x, dur: known ? Number(x.dur || x.duration) : 900, guess: !known }; // unknown lengths are learned while playing
  if (v.youtube) v.id = v.youtube;
  if (v.hls) { v.url = v.hls; v.kind = 'hls'; }
  if (!v.kind) v.kind = v.url ? (/\.m3u8(\?|$)/i.test(v.url) ? 'hls' : 'file') : 'youtube';
  return v;
}
/** Build the play order from a channel JSON: { items, auto?, shuffle?, epoch? }. */
export function buildLineup(data) {
  const seed = Math.floor(Date.parse(data.epoch || '2026-01-01T00:00:00Z') / 1000);
  const own = (data.items || []).map(normalize).filter(v => v.id || v.url);
  const found = (data.auto || data.filler || []).map(normalize).filter(v => v.id || v.url);
  return mix(data.shuffle ? shuffle(own, seed) : own, shuffle(found, seed + 7));
}

const CSS = `
:host{display:block;--cp-accent:#e0b24f;--cp-bg:#000;--cp-card:#16161a;--cp-line:#2b2a26;--cp-ink:#f4efe4;--cp-mute:#b5ad9c;--cp-radius:14px;color:var(--cp-ink);font:15px/1.5 system-ui,sans-serif}
.poster{position:absolute;inset:0;background:#000 center/cover no-repeat;pointer-events:none;transition:opacity .4s}.poster[hidden]{display:block;opacity:0}
.screen{position:relative;aspect-ratio:16/9;background:var(--cp-bg);border-radius:var(--cp-radius);overflow:hidden}
.yt,.yt iframe,video{position:absolute;inset:0;width:100%;height:100%;border:0;background:#000}
video{object-fit:contain}
.slate{position:absolute;inset:0;display:grid;place-items:center;text-align:center;padding:24px;background:radial-gradient(circle at 50% 40%,#1b2a7a,#07070a 70%)}
.slate h2{margin:0 0 6px;color:var(--cp-accent);font-size:clamp(22px,4vw,40px)}
.slate p{margin:0;color:var(--cp-mute)}
.onair{position:absolute;top:12px;left:12px;background:#c2412d;color:#fff;font:700 11px/1 system-ui;letter-spacing:.15em;padding:6px 9px;border-radius:6px}
.bug{position:absolute;right:12px;bottom:12px;display:flex;gap:8px;align-items:center;background:rgba(0,0,0,.55);padding:6px 10px;border-radius:99px;font-size:12px;letter-spacing:.08em;pointer-events:none}
.bug img{width:22px;height:22px;border-radius:50%}
.sound{position:absolute;left:50%;bottom:14px;transform:translateX(-50%);background:var(--cp-accent);color:#111;border:0;border-radius:99px;padding:10px 16px;font-weight:700;cursor:pointer}
.now{padding:12px 2px}
.now small{color:var(--cp-accent);letter-spacing:.06em;font-size:12px}
.now h3{margin:2px 0 0;font-size:clamp(18px,2.6vw,24px)}
.bar{height:5px;background:#23232b;border-radius:99px;overflow:hidden;margin-top:8px}.bar i{display:block;height:100%;width:0;background:var(--cp-accent)}
.meta,.credit{color:var(--cp-mute);font-size:13px;margin-top:4px}.credit a{color:var(--cp-accent)}
.guide{display:grid;gap:6px;margin-top:8px}
.row{display:grid;grid-template-columns:80px minmax(0,1fr) auto;gap:10px;align-items:center;background:var(--cp-card);border:1px solid var(--cp-line);border-radius:10px;padding:10px 12px}
.row.on{border-color:var(--cp-accent)}.row b{color:var(--cp-accent);font-size:14px}.row .d{color:var(--cp-mute);font-size:13px}
[hidden]{display:none!important}
`;

export class ChannelPlayer extends HTMLElement {
  static get observedAttributes() { return ['src']; }
  constructor() {
    super();
    this.attachShadow({ mode: 'open' }).innerHTML = `<style>${CSS}</style>
      <div class="screen" part="screen"><div class="yt"><div id="yt"></div></div><div class="poster" hidden></div><video playsinline muted preload="auto" hidden></video>
        <div class="slate" part="slate"><div><h2></h2><p>Loading the channel…</p></div></div>
        <span class="onair" hidden>ON AIR</span><div class="bug" part="bug" hidden></div>
        <button class="sound" type="button" hidden>Tap for sound</button></div>
      <div class="now" part="now"><small>NOW PLAYING</small><h3>—</h3><div class="bar"><i></i></div><div class="meta"></div><div class="credit"></div></div>
      <div class="guide" part="guide"></div>`;
    const $ = s => this.shadowRoot.querySelector(s);
    this.el = { screen: $('.screen'), yt: $('.yt'), poster: $('.poster'), video: $('video'), slate: $('.slate'), slateT: $('.slate h2'), slateP: $('.slate p'), onair: $('.onair'),
      bug: $('.bug'), sound: $('.sound'), title: $('.now h3'), bar: $('.bar i'), meta: $('.meta'), credit: $('.credit'), guide: $('.guide'), now: $('.now') };
    this.list = []; this.cur = -1; this.muted = true; this.ready = false; this.yt = null; this.hls = null; this.epoch = 0;
    this.el.sound.onclick = () => this.unmute();
    this.el.video.addEventListener('ended', () => this.ended());
    this.el.video.addEventListener('durationchange', () => { if (!this.el.video.hidden) this.learn(this.el.video.duration); });
    this.el.video.addEventListener('error', () => { if (!this.el.video.hidden && this.el.video.getAttribute('src')) this.skip(); });
  }
  connectedCallback() {
    if (this.hasAttribute('no-guide')) this.el.guide.hidden = true;
    if (this.hasAttribute('no-now')) this.el.now.hidden = true;
    const logo = this.getAttribute('logo'), name = this.getAttribute('name');
    if (logo || name) { this.el.bug.hidden = false; this.el.bug.innerHTML = `${logo ? `<img src="${esc(logo)}" alt="">` : ''}<span>${esc(name || '')}</span>`; }
    this.el.slateT.textContent = name || 'Now playing';
    if (this.getAttribute('src')) this.load(this.getAttribute('src'));
  }
  disconnectedCallback() { clearInterval(this.timer); clearInterval(this.refresh); try { this.yt?.destroy(); this.hls?.destroy(); } catch (e) {} }
  attributeChangedCallback(n, a, b) { if (n === 'src' && a !== null && a !== b && this.isConnected) this.load(b); }

  /** Load a channel from a URL (JSON) or set it directly with .channel = {...}. */
  async load(url) {
    try { const r = await fetch(url, { cache: 'no-store' }); if (!r.ok) throw new Error(r.status); this.channel = await r.json(); }
    catch (e) { this.slate('Off air', 'The channel could not be loaded. Try again soon.'); this.emit('error', { error: e }); }
    const every = Number(this.getAttribute('refresh') || 0);
    clearInterval(this.refresh); if (every > 0) this.refresh = setInterval(() => this.reload(url), every * 1000);
  }
  async reload(url) { try { const d = await (await fetch(url, { cache: 'no-store' })).json(); const before = JSON.stringify(this.list.map(x => x.id || x.url)); this.data = d; const next = buildLineup(d); if (JSON.stringify(next.map(x => x.id || x.url)) !== before) { this.list = next; this.cur = -1; this.tick(); } } catch (e) {} }

  set channel(d) {
    this.data = d; this.epoch = Date.parse(d.epoch || '2026-01-01T00:00:00Z');
    if (d.name) { this.el.slateT.textContent = d.name; if (!this.el.bug.hidden && !this.getAttribute('name')) this.el.bug.querySelector('span').textContent = d.name; }
    this.list = buildLineup(d);
    if (!this.list.length) { this.slate(d.name || 'Coming soon', d.emptyMessage || 'New shows are on the way. Check back soon.'); return; }
    clearInterval(this.timer); this.timer = setInterval(() => this.tick(), 1000); this.cur = -1; this.renderGuide();
    const needYT = this.list.some(v => v.kind === 'youtube');
    if (this.ready && (this.yt || !needYT)) return this.tick(); // already on air: just switch lineups
    this.tick();
    if (needYT) this.startYouTube(); else this.goLive();
  }
  get channel() { return this.data; }
  get position() { return positionAt(this.list, this.epoch); }

  emit(type, detail) { this.dispatchEvent(new CustomEvent(type, { detail, bubbles: true, composed: true })); }
  slate(t, p) { this.el.slate.hidden = false; this.el.slateT.textContent = t; this.el.slateP.textContent = p; }
  goLive() { this.ready = true; this.el.slate.hidden = true; this.el.onair.hidden = false; this.el.sound.hidden = !this.muted; this.play(); this.emit('live'); }
  // Show the video's thumbnail instead of a black box until it is actually playing.
  poster(id) { const el = this.el.poster; if (!el) return; el.style.backgroundImage = id ? `url(https://i.ytimg.com/vi/${id}/hqdefault.jpg)` : ''; el.hidden = !id; }
  // Browsers sometimes ignore autoplay: nudge the muted player to start, a couple of times.
  kick(id) {
    clearTimeout(this._kick);
    const tries = [1500, 4000, 9000]; let n = 0;
    const go = () => { try { if (this.list[this.cur]?.id !== id || this.yt.getPlayerState?.() === 1) return; if (this.muted) this.yt.mute(); this.yt.playVideo(); } catch (e) {} if (++n < tries.length) this._kick = setTimeout(go, tries[n] - tries[n - 1]); };
    this._kick = setTimeout(go, tries[0]);
  }
  // Playing: hide the thumbnail and show the real YouTube title if the lineup's label differs.
  playing() {
    if (this.el.poster) this.el.poster.hidden = true;
    try { const real = this.yt.getVideoData?.()?.title, v = this.list[this.cur]; if (real && v && real !== v.title) { v.title = real; this.el.title.textContent = real; this.renderGuide?.(); } } catch (e) {}
  }
  unmute() {
    this.muted = false; this.el.video.muted = false; if (!this.el.video.hidden) this.el.video.play().catch(() => {});
    try { this.yt.unMute(); this.yt.setVolume(100); if (this.el.video.hidden) this.yt.playVideo(); } catch (e) {}
    this.el.sound.hidden = true;
  }
  // A video finished before its listed length ended: move the clock on so the channel doesn't stall.
  ended() { const p = this.position; if (p && p.index === this.cur && this.list[p.index].dur - p.offset > 2) this.skip(); else { this.cur = -1; this.tick(); } }
  // Learn the real length of an item listed without one (only on this viewer's copy).
  learn(d) {
    const v = this.list[this.cur]; if (!v || !v.guess || !(d > 0) || !isFinite(d)) return;
    const p = this.position; if (!p || p.index !== this.cur) return;
    v.dur = Math.round(d); v.guess = false;
    // keep this exact moment on screen: re-anchor the clock so index and offset stay the same
    const before = this.list.slice(0, p.index).reduce((a, x) => a + x.dur, 0);
    this.epoch = Date.now() - (before + Math.min(p.offset, v.dur - 1)) * 1000;
    this.renderGuide(); this.emit('learn', { item: v, dur: v.dur });
  }
  skip() { const p = this.position; if (!p) return; this.epoch -= (this.list[p.index].dur - p.offset) * 1000; this.cur = -1; this.tick(); this.emit('skip', { item: this.list[p.index] }); }

  async startYouTube() {
    try {
      if (!window.YT?.Player) { const prev = window.onYouTubeIframeAPIReady; const ready = new Promise(r => (window.onYouTubeIframeAPIReady = () => { prev && prev(); r(); })); await load(YT_API); await ready; }
      this.yt = new YT.Player(this.shadowRoot.getElementById('yt'), {
        playerVars: { autoplay: 1, mute: 1, playsinline: 1, controls: 0, modestbranding: 1, rel: 0, disablekb: 1, iv_load_policy: 3 },
        events: { onReady: () => this.goLive(), onStateChange: e => { if (e.data === 1) { this.learn(this.yt.getDuration?.()); this.playing(); } if (e.data === 0) this.ended(); }, onError: () => { if (this.list[this.cur]?.kind === 'youtube') this.skip(); } }
      });
    } catch (e) { if (this.list.some(v => v.kind !== 'youtube')) this.goLive(); else this.slate(this.data.name || 'Off air', 'Video could not load here.'); }
  }

  async play() {
    const p = this.position; if (!p) return; const v = this.list[p.index]; this.cur = p.index;
    const vid = this.el.video;
    if (this.hls) { try { this.hls.destroy(); } catch (e) {} this.hls = null; }
    if (v.kind === 'youtube') {
      vid.pause(); vid.removeAttribute('src'); vid.hidden = true; this.el.yt.style.visibility = '';
      this.poster(v.id);
      if (this.yt?.loadVideoById) { this.yt.loadVideoById({ videoId: v.id, startSeconds: Math.floor(p.offset) }); this.muted ? this.yt.mute() : this.yt.unMute(); this.kick(v.id); }
    } else {
      this.poster(null); clearTimeout(this._kick);
      try { this.yt?.pauseVideo(); } catch (e) {} this.el.yt.style.visibility = 'hidden'; vid.hidden = false; vid.muted = this.muted;
      const seek = () => { const q = this.position; try { if (!v.live) vid.currentTime = q && q.index === p.index ? q.offset : p.offset; } catch (e) {} vid.play().catch(() => {}); };
      if (v.kind === 'hls' && !vid.canPlayType('application/vnd.apple.mpegurl')) {
        try { await load(HLS_JS); this.hls = new window.Hls({ lowLatencyMode: true }); this.hls.loadSource(v.url); this.hls.attachMedia(vid); this.hls.on(window.Hls.Events.MANIFEST_PARSED, seek);
          this.hls.on(window.Hls.Events.ERROR, (_, d) => { if (d.fatal) this.skip(); }); } catch (e) { this.skip(); }
      } else { vid.src = v.url; vid.onloadedmetadata = seek; }
    }
    this.renderNow(v); this.emit('change', { item: v, index: p.index });
  }
  tick() {
    const p = this.position; if (!p) return; const v = this.list[p.index];
    this.el.bar.style.width = (p.offset / v.dur * 100).toFixed(1) + '%';
    this.el.meta.textContent = `${fmt(p.offset)} / ${fmt(v.dur)}`;
    if (p.index !== this.cur) { if (this.ready) this.play(); else this.renderNow(v); this.renderGuide(); }
  }
  renderNow(v) {
    this.el.title.textContent = v.title || 'Untitled';
    const lic = v.licenseUrl ? `<a href="${esc(v.licenseUrl)}" target="_blank" rel="noopener">${esc(v.license)}</a>` : esc(v.license || '');
    this.el.credit.innerHTML = v.credit ? `From ${esc(v.credit)}${lic ? ' · ' + lic : ''}${v.link ? ` · <a href="${esc(v.link)}" target="_blank" rel="noopener">Original ↗</a>` : ''}` : '';
  }
  renderGuide() {
    if (this.el.guide.hidden) return; const p = this.position; if (!p) return;
    const n = Number(this.getAttribute('guide-rows') || 8); let start = Date.now() - p.offset * 1000; const rows = [];
    for (let k = 0; k < Math.min(n, this.list.length * 3); k++) { const v = this.list[(p.index + k) % this.list.length]; rows.push(`<div class="row ${k ? '' : 'on'}"><b>${k ? esc(new Date(start).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })) : 'NOW'}</b><span>${esc(v.title || 'Untitled')}</span><span class="d">${fmt(v.dur)}</span></div>`); start += v.dur * 1000; }
    this.el.guide.innerHTML = rows.join('');
  }
}
if (!customElements.get('channel-player')) customElements.define('channel-player', ChannelPlayer);
