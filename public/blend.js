/* Blend engine — shared by the app, the kitchen screen and the server.
   Builds finished-product formulas (percent of the bottle) and checks them:
   per-ingredient ceilings, scalp-safe totals, flash point, labeling. */
(function (g) {
  const round = (n, d = 3) => Math.round(n * 10 ** d) / 10 ** d;

  function index(shop) {
    const m = {};
    for (const i of shop.library) m[i.id] = i;
    return m;
  }

  // Signature perfume oil: concentrate diluted into the carrier
  function perfume(sig, shop) {
    const c = shop.perfumeConc / 100;
    const out = sig.f.map(([id, p]) => ({ id, pct: round(p * c) }));
    for (const [id, p] of shop.perfumeCarrier) out.push({ id, pct: p });
    return merge(out);
  }

  // Custom hair oil: chosen carriers + optional scent at a scalp-safe strength
  // cfg = { carriers:[id], strength: 0|1|2, scent: null | {kind:'sig', id} | {kind:'eo', ids:[id]} }
  function hair(cfg, shop) {
    const H = shop.hair;
    const carriers = [...new Set(cfg.carriers || [])].slice(0, H.maxCarriers);
    let eoTotal = 0, out = [];
    if (cfg.scent) {
      eoTotal = (H.strengths[cfg.strength] || H.strengths[1])[1];
      if (cfg.scent.kind === 'sig') {
        const s = shop.signatures.find(x => x.id === cfg.scent.id);
        if (s) out = s.f.map(([id, p]) => ({ id, pct: round(p / 100 * eoTotal) }));
      } else {
        const ids = [...new Set(cfg.scent.ids || [])].slice(0, H.maxEos);
        out = ids.map(id => ({ id, pct: round(eoTotal / ids.length) }));
      }
    }
    const vite = 0.5;
    const rest = 100 - out.reduce((a, x) => a + x.pct, 0) - vite;
    for (const id of carriers) out.push({ id, pct: round(rest / (carriers.length || 1)) });
    out.push({ id: 'vite', pct: vite });
    return merge(out);
  }

  // Custom hair butter: 1-2 butters (65% of the base) + up to 2 oils (35%), same scent rules as hair oil
  // cfg = { butters:[id], carriers:[id], strength, scent }
  function butter(cfg, shop) {
    const H = shop.hair;
    const butters = [...new Set(cfg.butters || [])].slice(0, H.maxButters || 2);
    const carriers = [...new Set(cfg.carriers || [])].slice(0, H.maxButterOils || 2);
    const scented = hair({ carriers: [], strength: cfg.strength, scent: cfg.scent }, shop).filter(x => x.id !== 'vite');
    const eo = scented.reduce((a, x) => a + x.pct, 0), vite = 0.5;
    const rest = 100 - eo - vite;
    const bShare = carriers.length ? rest * 0.65 : rest;
    const out = [...scented];
    for (const id of butters) out.push({ id, pct: round(bShare / butters.length) });
    for (const id of carriers) out.push({ id, pct: round((rest - bShare) / carriers.length) });
    out.push({ id: 'vite', pct: vite });
    return merge(out);
  }

  function merge(list) {
    const m = new Map();
    for (const x of list) m.set(x.id, round((m.get(x.id) || 0) + x.pct));
    return [...m].map(([id, pct]) => ({ id, pct })).sort((a, b) => b.pct - a.pct);
  }

  // cat: 'perfume' | 'hair'
  function check(formula, cat, shop) {
    const L = index(shop), issues = [], flags = new Set();
    let eoTotal = 0, lowest = null;
    const unknownFP = [];
    for (const { id, pct } of formula) {
      const i = L[id];
      if (!i) { issues.push(`Unknown ingredient "${id}"`); continue; }
      (i.flags || []).forEach(f => flags.add(f));
      if (i.type !== 'eo') continue;
      eoTotal += pct;
      const cap = cat === 'hair' ? i.hairCap : i.cap;
      if (cat === 'perfume' && i.hairOnly) issues.push(`${i.name} is set up for hair oils only`);
      if (cap != null && pct > cap + 1e-9) issues.push(`${i.name} is ${round(pct, 2)}%, over its ${cap}% ceiling`);
      if (i.fp == null) unknownFP.push(i.name);
      else if (!lowest || i.fp < lowest.fp) lowest = { name: i.name, fp: i.fp };
    }
    if (cat === 'hair' && eoTotal > 2 + 1e-9) issues.push(`Essential oils total ${round(eoTotal, 2)}%, over the 2% scalp limit`);
    const total = formula.reduce((a, x) => a + x.pct, 0);
    if (Math.abs(total - 100) > 0.05) issues.push(`Formula adds up to ${round(total, 2)}%, not 100%`);
    return {
      ok: !issues.length, issues, eoTotal: round(eoTotal, 2), lowestFP: lowest, unknownFP,
      flags: [...flags],
      inci: formula.filter(x => L[x.id]).map(x => L[x.id].inci)
    };
  }

  // Shipping status from a batch's recorded flash point (°C), per USPS Pub 52 thresholds
  function shipClass(fp) {
    if (fp == null || fp === '') return { code: 'untested', text: 'Flash point not recorded: hold, or pickup only' };
    fp = Number(fp);
    if (fp <= -7) return { code: 'no', text: 'Not mailable' };
    if (fp <= 60) return { code: 'flammable', text: 'Flammable liquid (≤60°C): ground only, limited quantity, Packaging Instruction 3A' };
    if (fp < 93) return { code: 'combustible', text: 'Combustible liquid (60–93°C): ground, limited quantity, Packaging Instruction 3B' };
    return { code: 'ok', text: 'Above 93°C: ships as ordinary mail' };
  }

  const api = { index, perfume, hair, butter, check, shipClass, round };
  g.Blend = api;
})(typeof globalThis !== 'undefined' ? globalThis : this);
