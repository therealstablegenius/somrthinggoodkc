/* Order tracker — a Domino's-style kitchen progress meter. No dependencies.
 * Shared by Dreamcatchers M.C. and Something Good. Load once with <script src="/order-tracker.js"></script>, then:
 *   OrderTracker.html({ steps, at, headline, sub, compact, cancelled, settled })  → HTML string (settled: show the current step as reached, e.g. Ready)
 *   steps: [{ label, icon, say }]   at: index of the current step (the last step = finished)
 *   OrderTracker.since(timestamp)   → "just now" / "6 min ago"
 * Theme with CSS variables on any ancestor: --ot-accent, --ot-hot, --ot-track, --ot-ink, --ot-mute.
 */
(function () {
  if (window.OrderTracker) return;
  const CSS = `
.ot{--a:var(--ot-accent,#e0b24f);--h:var(--ot-hot,#ff6a3d);--t:var(--ot-track,#2a2730);--i:var(--ot-ink,#f4efe4);--m:var(--ot-mute,#a79f90);color:var(--i);margin:14px 0}
.ot-head{text-align:center;margin-bottom:14px}
.ot-big{font-weight:800;font-size:clamp(20px,5.5vw,28px);line-height:1.15;letter-spacing:.01em}
.ot-now-word{background:linear-gradient(90deg,var(--a),var(--h),var(--a));background-size:200% auto;-webkit-background-clip:text;background-clip:text;color:transparent;animation:ot-shine 3s linear infinite}
.ot-sub{color:var(--m);font-size:14px;margin-top:4px}
.ot-track{display:flex;gap:5px;height:16px;border-radius:99px;overflow:hidden;background:var(--t);padding:3px;box-shadow:inset 0 1px 4px #0008}
.ot-seg{flex:1;position:relative;border-radius:99px;background:#ffffff10;overflow:hidden}
.ot-seg.done{background:var(--a)}
.ot-seg.now{background:#ffffff14}
.ot-seg.now .ot-fill{position:absolute;inset:0;border-radius:99px;background:repeating-linear-gradient(-45deg,var(--h) 0 10px,var(--a) 10px 20px);background-size:28px 28px;animation:ot-stripes .8s linear infinite,ot-grow 2.4s ease-in-out infinite alternate;box-shadow:0 0 14px var(--h)}
.ot-steps{display:flex;justify-content:space-between;margin-top:10px;gap:4px}
.ot-step{flex:1;display:flex;flex-direction:column;align-items:center;gap:5px;text-align:center;font-size:12px;font-weight:700;letter-spacing:.04em;text-transform:uppercase;color:var(--m)}
.ot-dot{display:grid;place-items:center;width:38px;height:38px;border-radius:50%;background:var(--t);border:2px solid #ffffff1a;font-size:18px;transition:transform .3s}
.ot-step.done{color:var(--i)}.ot-step.done .ot-dot{background:var(--a);color:#1a1208;border-color:transparent;font-size:16px}
.ot-step.now{color:var(--i)}.ot-step.now .ot-dot{border-color:var(--h);box-shadow:0 0 0 0 var(--h);animation:ot-ping 1.6s ease-out infinite;transform:scale(1.12)}
.ot.ot-finish .ot-step.now .ot-dot{background:var(--a);color:#1a1208;border-color:transparent;animation:ot-pop .6s ease-out 1}
.ot.ot-finish .ot-seg.now{background:var(--a)}.ot.ot-finish .ot-seg.now .ot-fill{display:none}
.ot-x .ot-track,.ot-x .ot-steps{opacity:.35;filter:grayscale(1)}
.ot-sm{margin:6px 0 0}.ot-sm .ot-track{height:10px;padding:2px;gap:3px}.ot-sm .ot-steps{margin-top:5px}.ot-sm .ot-dot{display:none}.ot-sm .ot-step{font-size:10px}
@keyframes ot-stripes{to{background-position:28px 0}}
@keyframes ot-grow{from{transform:translateX(-35%)}to{transform:translateX(0)}}
@keyframes ot-ping{to{box-shadow:0 0 0 12px #0000}}
@keyframes ot-pop{0%{transform:scale(.6)}70%{transform:scale(1.25)}100%{transform:scale(1.12)}}
@keyframes ot-shine{to{background-position:200% center}}
@media (prefers-reduced-motion:reduce){.ot *{animation:none!important}.ot-seg.now .ot-fill{transform:none}}`;
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  function inject() {
    if (document.getElementById('ot-css')) return;
    const s = document.createElement('style'); s.id = 'ot-css'; s.textContent = CSS; document.head.appendChild(s);
  }
  function html(o) {
    inject();
    const steps = o.steps || [], last = steps.length - 1, at = Math.max(0, Math.min(o.at ?? 0, last));
    const cls = ['ot', o.compact && 'ot-sm', o.cancelled && 'ot-x', (at === last || o.settled) && 'ot-finish'].filter(Boolean).join(' ');
    const state = i => (i < at ? 'done' : i === at ? 'now' : '');
    const say = o.headline ?? steps[at]?.say ?? steps[at]?.label ?? '';
    const head = o.compact ? '' : `<div class="ot-head"><div class="ot-big">${o.cancelled ? esc(say) : `<span class="ot-now-word">${esc(say)}</span>`}</div>${o.sub ? `<div class="ot-sub">${esc(o.sub)}</div>` : ''}</div>`;
    return `<div class="${cls}" role="progressbar" aria-valuemin="1" aria-valuemax="${steps.length}" aria-valuenow="${at + 1}" aria-valuetext="${esc(steps[at]?.label || '')}">${head}`
      + `<div class="ot-track" aria-hidden="true">${steps.map((s, i) => `<div class="ot-seg ${state(i)}"><div class="ot-fill"></div></div>`).join('')}</div>`
      + `<div class="ot-steps" aria-hidden="true">${steps.map((s, i) => `<div class="ot-step ${state(i)}"><span class="ot-dot">${i < at ? '✓' : esc(s.icon || i + 1)}</span><span>${esc(s.label)}</span></div>`).join('')}</div></div>`;
  }
  function since(t) {
    const ms = Date.now() - (typeof t === 'number' ? t : Date.parse(t));
    if (!(ms >= 0)) return '';
    const m = Math.floor(ms / 60000);
    return m < 1 ? 'just now' : m < 60 ? `${m} min ago` : `${Math.floor(m / 60)} hr ${m % 60} min ago`;
  }
  window.OrderTracker = { html, since };
})();
