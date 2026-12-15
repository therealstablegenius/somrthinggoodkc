// My Gifted Hands Catering — API Worker (food pop-ups, oils shop, Something Good TV)
import '../public/blend.js';
const Blend = globalThis.Blend;
import { discover, maybeDiscover, loadAuto, saveAuto, publicAuto, curatedFor, refreshCurated } from './tvfind.js';
// D1 (customers, orders) · R2 (menu, photos, receipts, exports) · Stripe Checkout · Twilio SMS · Web Push
const json = (d, s = 200, h = {}) => new Response(JSON.stringify(d), { status: s, headers: { 'content-type': 'application/json', ...h } });
const bad = (m, s = 400) => json({ error: m }, s);
const now = () => new Date().toISOString();
const uid = () => crypto.randomUUID();
const STATUSES = ['pending', 'paid', 'preparing', 'ready', 'done', 'cancelled'];

export default {
  async scheduled(event, env, ctx) {
    ctx.waitUntil(discover(env).catch(e => console.error('tv discover', e)));
  },
  async fetch(req, env, ctx) {
    env = await withKeys(env).catch(e => { console.error('push keys', e); return env; });
    const url = new URL(req.url);
    const p = url.pathname;
    try {
      // ---------- public ----------
      if (p === '/api/config') return json({
        name: env.BUSINESS_NAME, pay: !!env.STRIPE_SECRET, order: true,
        push: env.VAPID_PUBLIC || null, sms: !!(env.TWILIO_SID && env.TWILIO_FROM)
      });
      if (p === '/api/menu' && req.method === 'GET') return json(await getMenu(env, url), 200, { 'cache-control': 'no-cache' });
      if (p === '/api/photos') {
        const l = await env.BUCKET.list({ prefix: 'menu/' });
        return json(Object.fromEntries(l.objects.map(o => { const [, id, ext] = o.key.match(/^menu\/([\w-]+)\.(\w+)$/) || []; return [id, { ext, v: o.etag.slice(0, 8) }]; }).filter(x => x[0])), 200, { 'cache-control': 'no-cache' });
      }
      if (p.startsWith('/media/')) return media(env, p.slice(7));
      if (p === '/api/popups') return json(await publicPopups(env));
      if (p === '/api/board') return json(await board(env), 200, { 'cache-control': 'no-store' });
      if (p === '/api/social' && req.method === 'GET') {
        const o = await env.BUCKET.get('social.json');
        return json(o ? await o.json() : { posts: [] }, 200, { 'cache-control': 'public, max-age=60' });
      }
      if (p === '/api/kitchen' && req.method === 'GET') return json(await kitchenState(env), 200, { 'cache-control': 'no-cache' });
      if (p === '/api/shop' && req.method === 'GET') return json(await getShop(env, url), 200, { 'cache-control': 'no-cache' });
      if (p === '/api/shop/checkout' && req.method === 'POST') return shopCheckout(req, env, url);
      if (p === '/api/tv' && req.method === 'GET') { ctx.waitUntil(maybeDiscover(env).catch(e => console.error('tv discover', e))); return json(await getTv(env, url, ctx), 200, { 'cache-control': 'no-cache' }); }
      if (p === '/api/checkout' && req.method === 'POST') return checkout(req, env, url);
      if (p === '/api/stripe-webhook' && req.method === 'POST') return stripeWebhook(req, env, ctx, url);
      let m;
      if ((m = p.match(/^\/api\/order\/([\w-]+)$/)) && req.method === 'GET') {
        const po = await env.DB.prepare("SELECT id, stripe_session FROM orders WHERE id=? AND status='pending'").bind(m[1]).first();
        if (po) await confirmWithStripe(env, ctx, url, po);
        return orderStatus(env, m[1]);
      }
      if ((m = p.match(/^\/api\/order\/([\w-]+)\/push$/)) && req.method === 'POST') {
        const { sub } = await req.json();
        if (!sub?.endpoint?.startsWith('https://')) return bad('bad subscription');
        await env.DB.prepare('UPDATE orders SET push=?, updated=? WHERE id=?').bind(JSON.stringify(sub), now(), m[1]).run();
        return json({ ok: true });
      }
      if (p === '/api/push/note') {
        const n = await env.DB.prepare('SELECT title,body,url FROM notices WHERE endpoint=?').bind(url.searchParams.get('e') || '').first();
        return json(n || { title: env.BUSINESS_NAME, body: 'Update on your order.', url: '/' });
      }

      // ---------- admin ----------
      if (p === '/admin' || p === '/kitchen' || p === '/kitchen.html' || p === '/admin/') {
        if (p !== '/admin') return Response.redirect(new URL('/admin', url), 302);
        const r = await env.ASSETS.fetch(new Request(new URL('/kitchen', url)));
        return secure(new Response(r.body, { status: r.status, headers: r.headers }));
      }
      if (p === '/api/admin-session') {
        if (req.method === 'POST') return secure(await login(req, env, url));
        if (req.method === 'DELETE') return secure(json({ ok: true }, 200, { 'set-cookie': cookie('', 0) }));
        return bad('method', 405);
      }
      if (p.startsWith('/api/admin/')) {
        const who = await adminAuth(req, env, url);
        if (!who) return secure(bad('unauthorized', 401));
        if (p === '/api/admin/setup') return secure(json(await setupStatus(env)));
        return secure(await admin(req, env, url, p.slice(11), ctx));
      }
      return bad('not found', 404);
    } catch (e) {
      console.error(e);
      return bad('server error', 500);
    }
  }
};

// ---------- admin security ----------
// Login: ADMIN_PASSWORD (Cloudflare secret) → signed, HttpOnly, SameSite=Strict session cookie (12 h).
// ADMIN_TOKEN (optional secret) still works as a Bearer key for scripts. Changing the password signs everyone out.
const SESSION_H = 12, MAX_FAILS = 8, FAIL_WINDOW_MIN = 15;
const enc = new TextEncoder();
const adminSecret = env => env.ADMIN_PASSWORD || env.ADMIN_TOKEN || '';
async function sha(s) { return new Uint8Array(await crypto.subtle.digest('SHA-256', enc.encode(s))); }
async function same(a, b) { const [x, y] = await Promise.all([sha(a), sha(b)]); let d = 0; for (let i = 0; i < 32; i++) d |= x[i] ^ y[i]; return d === 0; }
async function sign(env, msg) {
  const k = await crypto.subtle.importKey('raw', enc.encode('mgh-session:' + adminSecret(env)), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
  return b64u(await crypto.subtle.sign('HMAC', k, enc.encode(msg)));
}
function cookie(v, maxAge) { return `__Host-mgh_admin=${v}; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=${maxAge}`; }
function secure(r) {
  const h = new Headers(r.headers);
  h.set('cache-control', 'no-store'); h.set('x-robots-tag', 'noindex, nofollow'); h.set('x-frame-options', 'DENY');
  h.set('referrer-policy', 'no-referrer'); h.set('x-content-type-options', 'nosniff');
  h.set('content-security-policy', "frame-ancestors 'none'; base-uri 'self'; form-action 'self'");
  return new Response(r.body, { status: r.status, headers: h });
}
async function adminAuth(req, env, url) {
  if (!adminSecret(env)) return null;
  const auth = req.headers.get('authorization') || '';
  if (env.ADMIN_TOKEN && auth.startsWith('Bearer ') && await same(auth.slice(7), env.ADMIN_TOKEN)) return 'token';
  const c = (req.headers.get('cookie') || '').match(/(?:^|;\s*)__Host-mgh_admin=([\w-]+)\.([\w-]+)/);
  if (!c || +c[1] * 1000 < Date.now() || !await same(c[2], await sign(env, c[1]))) return null;
  // cookie sessions: writes must come from this site (CSRF guard on top of SameSite=Strict)
  if (!['GET', 'HEAD'].includes(req.method) && req.headers.get('origin') !== url.origin) return null;
  return 'session';
}
async function login(req, env, url) {
  if (!adminSecret(env)) return bad('Admin password is not set yet. Add ADMIN_PASSWORD in Cloudflare (see the Setup page in the README).', 503);
  if (req.headers.get('origin') !== url.origin) return bad('forbidden', 403);
  const ip = req.headers.get('cf-connecting-ip') || 'local';
  const since = Date.now() - FAIL_WINDOW_MIN * 60000;
  const f = await env.DB.prepare('SELECT COUNT(*) n FROM admin_logins WHERE ip=? AND ok=0 AND at>?').bind(ip, since).first();
  if ((f?.n || 0) >= MAX_FAILS) return bad(`Too many tries. Wait ${FAIL_WINDOW_MIN} minutes.`, 429);
  const { password } = await req.json().catch(() => ({}));
  const ok = typeof password === 'string' && password.length <= 256 && await same(password, adminSecret(env));
  await env.DB.prepare('INSERT INTO admin_logins (ip, at, ok, agent) VALUES (?,?,?,?)')
    .bind(ip, Date.now(), ok ? 1 : 0, (req.headers.get('user-agent') || '').slice(0, 120)).run();
  if (!ok) { await new Promise(r => setTimeout(r, 600)); return bad('Wrong password.', 401); }
  const exp = String(Math.floor(Date.now() / 1000) + SESSION_H * 3600);
  return json({ ok: true, hours: SESSION_H }, 200, { 'set-cookie': cookie(`${exp}.${await sign(env, exp)}`, SESSION_H * 3600) });
}
async function setupStatus(env) {
  const has = k => !!env[k];
  const logins = (await env.DB.prepare('SELECT ip, at, ok, agent FROM admin_logins ORDER BY at DESC LIMIT 12').all()).results;
  return {
    worker: 'gifted-hands',
    secrets: {
      ADMIN_PASSWORD: has('ADMIN_PASSWORD'), ADMIN_TOKEN: has('ADMIN_TOKEN'), STRIPE_SECRET: has('STRIPE_SECRET'),
      STRIPE_WEBHOOK_SECRET: has('STRIPE_WEBHOOK_SECRET'), TWILIO_SID: has('TWILIO_SID'), TWILIO_TOKEN: has('TWILIO_TOKEN'),
      VAPID_PRIVATE_JWK: has('VAPID_PRIVATE_JWK'), YOUTUBE_API_KEY: has('YOUTUBE_API_KEY'), RESEND_API_KEY: has('RESEND_API_KEY')
    },
    vars: { TWILIO_FROM: has('TWILIO_FROM'), OWNER_PHONE: has('OWNER_PHONE'), OWNER_EMAIL: has('OWNER_EMAIL'), VAPID_PUBLIC: has('VAPID_PUBLIC') },
    adminAlertDevices: (await env.DB.prepare('SELECT COUNT(*) n FROM admin_push').first())?.n || 0,
    stripeMode: env.STRIPE_SECRET ? (env.STRIPE_SECRET.startsWith('sk_live') || env.STRIPE_SECRET.startsWith('rk_live') ? 'live' : 'test') : null,
    weakPassword: !!env.ADMIN_PASSWORD && env.ADMIN_PASSWORD.length < 14,
    logins
  };
}

// ---------- menu ----------
async function getMenu(env, url) {
  const o = await env.BUCKET.get('menu.json');
  if (o) return o.json();
  const r = await env.ASSETS.fetch(new Request(new URL('/menu.json', url)));
  return r.json();
}
function cleanExtras(i, s) {
  const ch = (Array.isArray(i.ch) ? i.ch : []).map(g => ({ n: s(g.n, 30), o: (Array.isArray(g.o) ? g.o : []).map(v => s(v, 40)).filter(Boolean).slice(0, 12) })).filter(g => g.n && g.o.length).slice(0, 6);
  const ex = (Array.isArray(i.ex) ? i.ex : []).map(e => [s(e[0], 40), Math.round(Number(e[1]) * 100) / 100]).filter(e => e[0] && e[1] >= 0 && e[1] < 1000).slice(0, 10);
  return { ...(ch.length ? { ch } : {}), ...(ex.length ? { ex } : {}) };
}
function cleanMenu(m) {
  const s = (v, n = 200) => String(v ?? '').trim().slice(0, n);
  if (!Array.isArray(m?.cats) || !Array.isArray(m?.items)) throw new Error('menu needs cats and items');
  const cats = m.cats.map(c => ({ id: s(c.id, 40).replace(/[^\w-]/g, ''), name: s(c.name, 60), ...(c.note ? { note: s(c.note, 300) } : {}) })).filter(c => c.id && c.name);
  const catIds = new Set(cats.map(c => c.id));
  const seen = new Set();
  const items = m.items.map(i => ({
    id: s(i.id, 40).replace(/[^\w-]/g, ''), cat: s(i.cat, 40), name: s(i.name, 80), d: s(i.d, 300),
    o: (Array.isArray(i.o) ? i.o : []).map(o => [s(o[0], 40), Math.round(Number(o[1]) * 100) / 100]).filter(o => o[0] && o[1] > 0 && o[1] < 10000),
    ...(i.t ? { t: s(i.t, 30) } : {}), ...(i.off ? { off: true } : {}), ...(i.feat ? { feat: true } : {}),
    ...cleanExtras(i, s)
  })).filter(i => i.id && i.name && catIds.has(i.cat) && i.o.length && !seen.has(i.id) && seen.add(i.id));
  return { cats, items, updated: now() };
}

// ---------- checkout ----------
const e164 = p => { const d = String(p || '').replace(/\D/g, ''); return d.length === 10 ? '+1' + d : d.length === 11 && d[0] === '1' ? '+' + d : null; };

async function checkout(req, env, url) {
  // Without Stripe set up, orders still go straight to the kitchen as pay-at-pickup.
  const payLater = !env.STRIPE_SECRET;
  const ks = await kitchenState(env);
  if (!ks.open) return bad(ks.message || 'The kitchen is closed right now. Check back soon!');
  const b = await req.json();
  const menu = await getMenu(env, url);
  const items = [];
  for (const c of (b.items || []).slice(0, 60)) {
    const it = menu.items.find(i => i.id === c.id && !i.off);
    const opt = it?.o[c.size];
    const qty = Math.min(Math.max(parseInt(c.qty) || 0, 0), 99);
    if (!it || !opt || !qty) return bad('An item in your order is no longer available. Refresh the menu.');
    const picks = [];
    for (const g of it.ch || []) {
      const v = c.ch?.[g.n];
      if (!g.o.includes(v)) return bad(`Pick your ${g.n.toLowerCase()} for ${it.name}.`);
      picks.push(v);
    }
    let extra = 0;
    for (const [label, price] of it.ex || []) {
      const n = Math.min(Math.max(parseInt(c.ex?.[label]) || 0, 0), 10);
      if (n) { extra += Math.round(price * 100) * n; picks.push(n > 1 ? `${label} ×${n}` : label); }
    }
    items.push({ id: it.id, name: it.name, size: opt[0], qty, cents: Math.round(opt[1] * 100) + extra, opt: picks.join(' · ') });
  }
  if (!items.length) return bad('Your order is empty.');
  const name = String(b.customer?.name || '').trim().slice(0, 80);
  const phone = e164(b.customer?.phone);
  if (!name || !phone) return bad('Name and a 10-digit phone number are needed.');
  const email = String(b.customer?.email || '').trim().slice(0, 120) || null;
  const smsOk = b.customer?.smsOk ? 1 : 0;
  const d = b.details || {};
  const kind = d.kind === 'catering' ? 'catering' : 'popup';
  let popupId = null, slot = null, how = d.how === 'Delivery' ? 'Delivery' : 'Pickup', date = d.date || null, time = d.time || null;
  if (kind === 'popup') {
    const pu = await env.DB.prepare("SELECT * FROM popups WHERE id=? AND status='open'").bind(d.popup || '').first();
    if (!pu) return bad('That pop-up is not taking orders. Pick another.');
    if (new Date(pu.cutoff) < new Date()) return bad('Ordering for that pop-up has closed.');
    const av = await availability(env, pu);
    const sl = av.slots.find(x => x.t === d.slot);
    if (!sl || sl.left < 1) return bad('That pickup time is full. Pick another time.');
    const allowed = pu.items ? new Set(JSON.parse(pu.items)) : null;
    for (const i of items) {
      if (allowed && !allowed.has(i.id)) return bad(`${i.name} is not on this pop-up's menu.`);
      const left = av.left[i.id];
      const want = items.filter(x => x.id === i.id).reduce((a, x) => a + x.qty, 0);
      if (left != null && want > left) return bad(left > 0 ? `Only ${left} ${i.name} left for this pop-up.` : `${i.name} is sold out for this pop-up.`);
    }
    popupId = pu.id; slot = sl.t; how = 'Pickup'; date = pu.date; time = sl.t;
  } else {
    if (!date || date < now().slice(0, 10)) return bad('Pick a catering date.');
  }
  const total = items.reduce((a, i) => a + i.cents * i.qty, 0);
  const t = now();

  // upsert customer by phone
  let cust = await env.DB.prepare('SELECT id FROM customers WHERE phone=?').bind(phone).first();
  if (cust) await env.DB.prepare('UPDATE customers SET name=?, email=COALESCE(?,email), sms_ok=? WHERE id=?').bind(name, email, smsOk, cust.id).run();
  else { cust = { id: uid() }; await env.DB.prepare('INSERT INTO customers (id,name,phone,email,sms_ok,created) VALUES (?,?,?,?,?,?)').bind(cust.id, name, phone, email, smsOk, t).run(); }

  const id = uid();
  await env.DB.prepare(`INSERT INTO orders (id,customer_id,kind,popup_id,slot,items,total_cents,status,how,event_date,event_time,guests,address,notes,push,created,updated)
    VALUES (?,?,?,?,?,?,?,'pending',?,?,?,?,?,?,?,?,?)`).bind(id, cust.id, kind, popupId, slot, JSON.stringify(items), total,
    how, date, time, parseInt(d.guests) || null,
    String(d.addr || '').slice(0, 200) || null, String(d.notes || '').slice(0, 1000) || null,
    b.push?.endpoint ? JSON.stringify(b.push) : null, t, t).run();

  if (payLater) {
    await env.DB.prepare("UPDATE orders SET stripe_session='PAY_AT_PICKUP' WHERE id=?").bind(id).run();
    await markPaid(env, null, url, id, { id: 'PAY_AT_PICKUP' });
    return json({ id, url: `${url.origin}/order.html?id=${id}&placed=1` });
  }

  const f = new URLSearchParams({
    mode: 'payment', client_reference_id: id, expires_at: String(Math.floor(Date.now() / 1000) + 1860), 'metadata[order_id]': id,
    success_url: `${url.origin}/order.html?id=${id}&paid=1`, cancel_url: `${url.origin}/#menu`
  });
  if (email) f.set('customer_email', email);
  items.forEach((i, n) => {
    f.set(`line_items[${n}][quantity]`, i.qty);
    f.set(`line_items[${n}][price_data][currency]`, 'usd');
    f.set(`line_items[${n}][price_data][unit_amount]`, i.cents);
    f.set(`line_items[${n}][price_data][product_data][name]`, `${i.name} (${[i.size, i.opt].filter(Boolean).join(' · ')})`.slice(0, 250));
  });
  let r, s;
  try {
    r = await fetch('https://api.stripe.com/v1/checkout/sessions', {
      method: 'POST', body: f, headers: { authorization: 'Bearer ' + env.STRIPE_SECRET, 'content-type': 'application/x-www-form-urlencoded' }
    });
    s = await r.json();
  } catch (e) { r = { ok: false }; s = String(e); }
  if (!r.ok) {
    console.error(s);
    await env.DB.prepare("UPDATE orders SET status='cancelled', updated=? WHERE id=?").bind(now(), id).run(); // release the slot
    return bad('Payment could not start. Please try again.', 502);
  }
  await env.DB.prepare('UPDATE orders SET stripe_session=? WHERE id=?').bind(s.id, id).run();
  return json({ id, url: s.url });
}

async function stripeWebhook(req, env, ctx, url) {
  const body = await req.text();
  if (!(await verifyStripe(body, req.headers.get('stripe-signature'), env.STRIPE_WEBHOOK_SECRET))) return bad('bad signature', 400);
  const ev = JSON.parse(body);
  if (ev.type === 'checkout.session.completed' && ev.data.object.payment_status === 'paid') {
    await markPaid(env, ctx, url, ev.data.object.metadata?.order_id, ev.data.object);
  }
  return json({ received: true });
}

// Every paid order reaches the kitchen, whichever path confirms it first:
// the Stripe webhook, the customer landing back on the order page, or the kitchen screen's refresh.
// The status flip is atomic, so the kitchen is alerted exactly once.
async function markPaid(env, ctx, url, id, session) {
  if (!id) return false;
  const o = await env.DB.prepare('SELECT o.*, c.name, c.phone, c.sms_ok, p.title AS popup_title FROM orders o JOIN customers c ON c.id=o.customer_id LEFT JOIN popups p ON p.id=o.popup_id WHERE o.id=?').bind(id).first();
  if (!o || o.status !== 'pending') return false;
  const t = now();
  const sh = session.collected_information?.shipping_details || session.shipping_details;
  const flip = await env.DB.prepare("UPDATE orders SET status='paid', updated=? WHERE id=? AND status='pending'").bind(t, id).run();
  if (!flip.meta?.changes) return false; // another path already confirmed it
  const stmts = [env.DB.prepare('UPDATE customers SET order_count=order_count+1, total_cents=total_cents+?, last_order=? WHERE id=?').bind(o.total_cents, t, o.customer_id)];
  if (sh?.address) {
    const a = sh.address;
    stmts.push(env.DB.prepare('UPDATE orders SET address=? WHERE id=?').bind([sh.name, a.line1, a.line2, `${a.city}, ${a.state} ${a.postal_code}`].filter(Boolean).join(', '), id));
  }
  await env.DB.batch(stmts);
  const work = Promise.all([
    env.BUCKET.put(`receipts/${t.slice(0, 7)}/${id}.json`, JSON.stringify({ ...o, status: 'paid', paid_at: t, stripe: session.id }), { httpMetadata: { contentType: 'application/json' } }),
    alertKitchen(env, { ...o, address: sh?.address ? [sh.name, sh.address.line1, sh.address.city].filter(Boolean).join(', ') : o.address }, url).catch(e => console.error('alert', e)),
    o.sms_ok ? sms(env, o.phone, `${env.BUSINESS_NAME}: thanks ${o.name.split(' ')[0]}, order ${orderNo(id)} is in. We'll text you when it's ready. Reply STOP to opt out.`) : null
  ]);
  if (ctx?.waitUntil) ctx.waitUntil(work); else await work;
  return true;
}

// Ask Stripe directly whether a pending order's checkout was paid.
async function confirmWithStripe(env, ctx, url, o) {
  if (!o?.stripe_session || !env.STRIPE_SECRET) return false;
  try {
    const r = await fetch('https://api.stripe.com/v1/checkout/sessions/' + encodeURIComponent(o.stripe_session), { headers: { authorization: 'Bearer ' + env.STRIPE_SECRET } });
    if (!r.ok) return false;
    const sess = await r.json();
    if (sess.payment_status !== 'paid' || (sess.metadata?.order_id && sess.metadata.order_id !== o.id)) return false;
    return await markPaid(env, ctx, url, o.id, sess);
  } catch (e) { console.error('stripe confirm', e); return false; }
}

// Safety net: whenever the kitchen screen refreshes (at most every 30 s), check recent unpaid checkouts with Stripe.
let lastSweep = 0;
async function sweepPending(env, ctx) {
  const since = new Date(Date.now() - 24 * 3600e3).toISOString();
  const { results } = await env.DB.prepare("SELECT id, stripe_session FROM orders WHERE status='pending' AND stripe_session IS NOT NULL AND created > ? ORDER BY created DESC LIMIT 50").bind(since).all();
  const url = new URL('https://' + (env.PUBLIC_HOST || 'somethinggoodkc.vip'));
  for (const o of results || []) await confirmWithStripe(env, ctx, url, o);
}

async function verifyStripe(payload, header, secret) {
  if (!header || !secret) return false;
  const parts = Object.fromEntries(header.split(',').map(kv => kv.split('=')));
  const sigs = header.split(',').filter(x => x.startsWith('v1=')).map(x => x.slice(3));
  if (!parts.t || Math.abs(Date.now() / 1000 - Number(parts.t)) > 300) return false;
  const key = await crypto.subtle.importKey('raw', new TextEncoder().encode(secret), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign']);
  const mac = new Uint8Array(await crypto.subtle.sign('HMAC', key, new TextEncoder().encode(`${parts.t}.${payload}`)));
  const hex = [...mac].map(b => b.toString(16).padStart(2, '0')).join('');
  return sigs.some(s => s.length === hex.length && [...s].reduce((a, c, i) => a | (c.charCodeAt(0) ^ hex.charCodeAt(i)), 0) === 0);
}

async function orderStatus(env, id) {
  const o = await env.DB.prepare('SELECT o.id,o.kind,o.slot,o.items,o.total_cents,o.status,o.how,o.event_date,o.event_time,o.created,o.updated,c.name,p.title AS popup_title,p.place,p.address FROM orders o JOIN customers c ON c.id=o.customer_id LEFT JOIN popups p ON p.id=o.popup_id WHERE o.id=?').bind(id).first();
  if (!o) return bad('not found', 404);
  return json({ ...o, number: orderNo(o.id), items: JSON.parse(o.items), name: o.name.split(' ')[0] });
}

// ---------- order numbers & kitchen alerts ----------
export const orderNo = id => 'GH-' + String(id).replace(/-/g, '').slice(0, 4).toUpperCase();
const itemLine = i => `${i.qty} × ${i.name}${[i.size !== 'Bowl' && i.size, i.opt].filter(Boolean).length ? ' (' + [i.size !== 'Bowl' && i.size, i.opt].filter(Boolean).join(', ') + ')' : ''}`;
// A paid order reaches the kitchen three ways: a text to OWNER_PHONE, an email to OWNER_EMAIL, and a push to every admin device that turned on alerts.
async function alertKitchen(env, o, url) {
  const items = (typeof o.items === 'string' ? JSON.parse(o.items) : o.items) || [];
  const no = orderNo(o.id), total = '$' + (o.total_cents / 100).toFixed(2);
  const when = [o.popup_title, o.event_date, o.slot && 'at ' + o.slot].filter(Boolean).join(' ');
  const kind = o.kind === 'shop' ? 'oils' : o.kind === 'catering' ? 'catering' : 'food';
  const admin = new URL('/admin', url).href;
  const short = `New ${kind} order ${no} from ${o.name}: ${total}. ${items.map(itemLine).join(', ').slice(0, 220)}${when ? '. ' + when : ''}${o.how ? ' · ' + o.how : ''}`;
  const jobs = [sms(env, env.OWNER_PHONE, short + `\n${admin}`)];
  if (env.OWNER_EMAIL && env.RESEND_API_KEY) {
    const rows = items.map(i => `<tr><td style="padding:4px 10px 4px 0">${esc(itemLine(i))}</td></tr>`).join('');
    jobs.push(fetch('https://api.resend.com/emails', {
      method: 'POST', headers: { authorization: 'Bearer ' + env.RESEND_API_KEY, 'content-type': 'application/json' },
      body: JSON.stringify({
        from: env.EMAIL_FROM || `${env.BUSINESS_NAME} <orders@somethinggoodkc.vip>`, to: env.OWNER_EMAIL.split(',').map(s => s.trim()),
        subject: `New ${kind} order ${no} · ${o.name} · ${total}`,
        html: `<div style="font-family:system-ui,sans-serif;font-size:15px"><h2 style="margin:0 0 6px">Order ${no}</h2><p style="margin:0 0 10px"><b>${esc(o.name)}</b>${o.phone ? ' · ' + esc(o.phone) : ''}<br>${esc([o.how, when].filter(Boolean).join(' · '))}${o.address ? '<br>' + esc(o.address) : ''}</p><table>${rows}</table>${o.notes ? `<p><b>Note:</b> ${esc(o.notes)}</p>` : ''}<p><b>${total} paid</b></p><p><a href="${admin}">Open the kitchen</a></p></div>`,
        text: short + '\n' + admin
      })
    }).then(r => r.ok || console.error('email', r.status)).catch(e => console.error('email', e)));
  }
  const subs = (await env.DB.prepare('SELECT sub FROM admin_push').all()).results;
  for (const s of subs) jobs.push(notify(env, JSON.parse(s.sub), { title: `New order ${no} · ${total}`, body: `${o.name}: ${items.map(itemLine).join(', ')}`.slice(0, 180), url: '/admin' })
    .then(ok => ok || env.DB.prepare('DELETE FROM admin_push WHERE sub=?').bind(s.sub).run()).catch(() => {}));
  return Promise.allSettled(jobs);
}
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// Pickup board: order numbers and stage only (no names, no money), for a TV at the pop-up.
async function board(env) {
  const since = new Date(Date.now() - 12 * 36e5).toISOString();
  const r = await env.DB.prepare("SELECT id, status, updated FROM orders WHERE status IN ('paid','preparing','ready') AND kind != 'shop' AND updated > ? ORDER BY updated ASC LIMIT 200").bind(since).all();
  return r.results.map(o => ({ number: orderNo(o.id), status: o.status }));
}

// ---------- pop-ups ----------
const HOLD = "(o.status IN ('paid','preparing','ready','done') OR (o.status='pending' AND o.created > ?))";
async function availability(env, pu) {
  const since = new Date(Date.now() - 31 * 60e3).toISOString();
  const rows = (await env.DB.prepare(`SELECT o.slot, o.items FROM orders o WHERE o.popup_id=? AND ${HOLD}`).bind(pu.id, since).all()).results;
  const per = {}, sold = {};
  for (const r of rows) { per[r.slot] = (per[r.slot] || 0) + 1; for (const i of JSON.parse(r.items)) sold[i.id] = (sold[i.id] || 0) + i.qty; }
  const limits = pu.limits ? JSON.parse(pu.limits) : {};
  const left = {};
  for (const [k, v] of Object.entries(limits)) left[k] = Math.max(0, v - (sold[k] || 0));
  return { slots: JSON.parse(pu.slots).map(s => ({ t: s.t, cap: s.cap, left: Math.max(0, s.cap - (per[s.t] || 0)) })), left, sold, orders: rows.length };
}
async function publicPopups(env) {
  const today = new Date(Date.now() - 6 * 3600e3).toISOString().slice(0, 10);
  const r = (await env.DB.prepare("SELECT * FROM popups WHERE status='open' AND date>=? ORDER BY date LIMIT 12").bind(today).all()).results;
  const out = [];
  for (const p of r) {
    const av = await availability(env, p);
    out.push({ id: p.id, title: p.title, place: p.place, address: p.address, date: p.date, cutoff: p.cutoff, note: p.note,
      items: p.items ? JSON.parse(p.items) : null, slots: av.slots.map(s => ({ t: s.t, left: s.left })), left: av.left,
      open: new Date(p.cutoff) > new Date() });
  }
  return out;
}
function cleanPopup(b) {
  const s = (v, n) => String(v ?? '').trim().slice(0, n);
  const date = s(b.date, 10);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date)) throw new Error('Pick a date.');
  if (isNaN(Date.parse(b.cutoff))) throw new Error('Set an order cutoff.');
  const slots = (Array.isArray(b.slots) ? b.slots : []).map(x => ({ t: s(x.t, 5), cap: Math.max(1, Math.min(500, parseInt(x.cap) || 0)) })).filter(x => /^\d{2}:\d{2}$/.test(x.t));
  if (!slots.length) throw new Error('Add at least one pickup time.');
  const limits = {};
  for (const [k, v] of Object.entries(b.limits || {})) { const n = parseInt(v); if (n >= 0 && /^[\w-]+$/.test(k)) limits[k] = n; }
  return {
    title: s(b.title, 80) || 'Pop-Up', place: s(b.place, 80), address: s(b.address, 160) || null, date,
    cutoff: new Date(b.cutoff).toISOString(), slots: JSON.stringify(slots),
    items: Array.isArray(b.items) && b.items.length ? JSON.stringify(b.items.map(x => s(x, 40))) : null,
    limits: Object.keys(limits).length ? JSON.stringify(limits) : null, note: s(b.note, 300) || null,
    status: ['open', 'closed', 'draft'].includes(b.status) ? b.status : 'open'
  };
}

async function media(env, key) {
  if (!/^menu\/[\w-]+\.(jpg|png|webp)$/.test(key)) return bad('not found', 404);
  const o = await env.BUCKET.get(key);
  if (!o) return bad('not found', 404);
  return new Response(o.body, { headers: { 'content-type': o.httpMetadata?.contentType || 'image/jpeg', 'cache-control': 'public, max-age=86400', etag: o.httpEtag } });
}

// ---------- admin ----------
async function admin(req, env, url, path, ctx) {
  const M = req.method;
  let m;
  if (path === 'ping') return json({ ok: true });

  if (path === 'menu' && M === 'PUT') {
    let menu;
    try { menu = cleanMenu(await req.json()); } catch (e) { return bad(e.message); }
    const prev = await env.BUCKET.get('menu.json');
    if (prev) await env.BUCKET.put(`menu-history/${now()}.json`, prev.body);
    await env.BUCKET.put('menu.json', JSON.stringify(menu), { httpMetadata: { contentType: 'application/json' } });
    return json(menu);
  }
  if ((m = path.match(/^photo\/([\w-]+)$/))) {
    for (const ext of ['jpg', 'png', 'webp']) await env.BUCKET.delete(`menu/${m[1]}.${ext}`);
    if (M === 'DELETE') return json({ ok: true });
    const type = req.headers.get('content-type') || '';
    const ext = { 'image/jpeg': 'jpg', 'image/png': 'png', 'image/webp': 'webp' }[type];
    if (!ext) return bad('Use a JPEG, PNG or WebP photo.');
    const buf = await req.arrayBuffer();
    if (buf.byteLength > 5e6) return bad('Photo must be under 5 MB.');
    const o = await env.BUCKET.put(`menu/${m[1]}.${ext}`, buf, { httpMetadata: { contentType: type } });
    return json({ ok: true, key: `menu/${m[1]}.${ext}`, etag: o.etag });
  }

  if (path === 'popups' && M === 'GET') {
    const r = (await env.DB.prepare('SELECT * FROM popups ORDER BY date DESC LIMIT 100').all()).results;
    const out = [];
    for (const p of r) { const av = await availability(env, p); out.push({ ...p, slots: av.slots, items: p.items ? JSON.parse(p.items) : null, limits: p.limits ? JSON.parse(p.limits) : {}, sold: av.sold, orders: av.orders }); }
    return json(out);
  }
  if ((m = path.match(/^popups(?:\/([\w-]+))?$/)) && (M === 'POST' || M === 'PUT')) {
    let v; try { v = cleanPopup(await req.json()); } catch (e) { return bad(e.message); }
    const id = m[1] || uid();
    if (m[1]) await env.DB.prepare('UPDATE popups SET title=?,place=?,address=?,date=?,cutoff=?,slots=?,items=?,limits=?,note=?,status=? WHERE id=?').bind(v.title, v.place, v.address, v.date, v.cutoff, v.slots, v.items, v.limits, v.note, v.status, id).run();
    else await env.DB.prepare('INSERT INTO popups (id,title,place,address,date,cutoff,slots,items,limits,note,status,created) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)').bind(id, v.title, v.place, v.address, v.date, v.cutoff, v.slots, v.items, v.limits, v.note, v.status, now()).run();
    return json({ id });
  }
  if ((m = path.match(/^popups\/([\w-]+)$/)) && M === 'DELETE') {
    const n = await env.DB.prepare("SELECT COUNT(*) n FROM orders WHERE popup_id=? AND status!='pending'").bind(m[1]).first();
    if (n.n) return bad('This pop-up has orders. Close it instead of deleting.');
    await env.DB.prepare('DELETE FROM orders WHERE popup_id=?').bind(m[1]).run();
    await env.DB.prepare('DELETE FROM popups WHERE id=?').bind(m[1]).run();
    return json({ ok: true });
  }
  if (path === 'social' && M === 'PUT') {
    const b = await req.json();
    const ok = /^https:\/\/(www\.|m\.|vm\.|vt\.)?(facebook\.com|fb\.watch|tiktok\.com|instagram\.com|x\.com|twitter\.com|youtube\.com|youtu\.be|threads\.net|threads\.com)\//;
    const posts = (Array.isArray(b.posts) ? b.posts : []).map(x => ({ url: String(x.url || '').trim().slice(0, 400), name: String(x.name || '').slice(0, 60), quote: String(x.quote || '').slice(0, 200) }))
      .filter(x => ok.test(x.url)).slice(0, 60);
    await env.BUCKET.put('social.json', JSON.stringify({ posts, updated: now() }), { httpMetadata: { contentType: 'application/json' } });
    return json({ posts });
  }
  if (path === 'kitchen' && M === 'PUT') {
    const b = await req.json();
    const st = { open: !!b.open, message: String(b.message || '').slice(0, 160), updated: now() };
    await env.BUCKET.put('kitchen.json', JSON.stringify(st), { httpMetadata: { contentType: 'application/json' } });
    return json(st);
  }
  if (path === 'shop' && M === 'PUT') {
    const shop = await req.json();
    try { validateShop(shop); } catch (e) { return bad(e.message); }
    const prev = await env.BUCKET.get('shop.json');
    if (prev) await env.BUCKET.put(`shop-history/${now()}.json`, prev.body);
    await env.BUCKET.put('shop.json', JSON.stringify(shop), { httpMetadata: { contentType: 'application/json' } });
    return json({ ok: true });
  }
  if (path === 'batches' && M === 'GET') {
    const r = await env.DB.prepare('SELECT * FROM batches ORDER BY made DESC, created DESC LIMIT 300').all();
    return json(r.results.map(b => ({ ...b, formula: JSON.parse(b.formula) })));
  }
  if (path === 'batches' && M === 'POST') {
    const b = await req.json(), shop = await getShop(env, url);
    let formula, kind, name, product;
    if (b.orderId) {
      const o = await env.DB.prepare('SELECT items FROM orders WHERE id=?').bind(b.orderId).first();
      const it = o && JSON.parse(o.items)[b.line || 0];
      if (!it?.formula) return bad('That order line has no formula to batch.');
      formula = it.formula; kind = it.kind; name = it.name; product = it.id;
    } else {
      const sig = shop.signatures.find(s => s.id === b.product);
      if (!sig) return bad('Pick a product.');
      formula = Blend.perfume(sig, shop); kind = 'perfume'; name = sig.name; product = sig.id;
    }
    const chk = Blend.check(formula, kind, shop);
    if (!chk.ok) return bad('Formula fails its safety check: ' + chk.issues.join('; '));
    const made = /^\d{4}-\d{2}-\d{2}$/.test(b.made) ? b.made : now().slice(0, 10);
    const rd = new Date(made + 'T12:00:00Z'); rd.setUTCDate(rd.getUTCDate() + (shop.cureDays[kind] || 0));
    const day = made.slice(2).replace(/-/g, '');
    const n = (await env.DB.prepare('SELECT COUNT(*) n FROM batches WHERE made=?').bind(made).first()).n + 1;
    const id = `GH-${product.replace(/[^a-z0-9]/gi, '').slice(0, 6).toUpperCase()}-${day}-${n}`;
    await env.DB.prepare('INSERT INTO batches (id,product,name,kind,formula,units,made,ready,fp,ifra_ref,lots,order_id,notes,status,created) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)')
      .bind(id, product, name, kind, JSON.stringify(formula), Math.max(1, parseInt(b.units) || 1), made, rd.toISOString().slice(0, 10),
        b.fp === '' || b.fp == null ? null : Number(b.fp), String(b.ifra || '').slice(0, 300) || null, String(b.lots || '').slice(0, 500) || null,
        b.orderId || null, String(b.notes || '').slice(0, 500) || null, 'curing', now()).run();
    return json({ id });
  }
  if ((m = path.match(/^batches\/([\w-]+)$/)) && M === 'PATCH') {
    const b = await req.json();
    const st = ['curing', 'ready', 'sold', 'recalled'].includes(b.status) ? b.status : null;
    await env.DB.prepare('UPDATE batches SET fp=COALESCE(?,fp), ifra_ref=COALESCE(?,ifra_ref), lots=COALESCE(?,lots), status=COALESCE(?,status), notes=COALESCE(?,notes) WHERE id=?')
      .bind(b.fp === '' || b.fp == null ? null : Number(b.fp), b.ifra ?? null, b.lots ?? null, st, b.notes ?? null, m[1]).run();
    return json({ ok: true });
  }
  if (path === 'orders/clear-board' && M === 'POST') {
    const r = await env.DB.prepare("UPDATE orders SET status='done', updated=? WHERE status='ready'").bind(now()).run();
    return json({ cleared: r.meta.changes });
  }
  if (path === 'alerts' && M === 'POST') {
    const { sub } = await req.json();
    if (!sub?.endpoint?.startsWith('https://')) return bad('bad subscription');
    await env.DB.prepare('INSERT OR REPLACE INTO admin_push (endpoint, sub, created) VALUES (?,?,?)').bind(sub.endpoint, JSON.stringify(sub), now()).run();
    return json({ ok: true });
  }
  if (path === 'alerts' && M === 'DELETE') {
    const { endpoint } = await req.json(); await env.DB.prepare('DELETE FROM admin_push WHERE endpoint=?').bind(String(endpoint || '')).run(); return json({ ok: true });
  }
  if (path === 'alerts/test' && M === 'POST') {
    const r = await alertKitchen(env, { id: '0000test', name: 'Test Customer', phone: '', kind: 'popup', how: 'Pickup', total_cents: 1300, items: [{ qty: 1, name: 'Spicy Bowl', size: 'Sausage', opt: 'Spicy' }] }, url);
    return json({ ok: true, sent: r.map(x => x.status === 'fulfilled' && x.value !== false) });
  }
  if (path === 'tv/auto' && M === 'GET') return json(await loadAuto(env));
  if (path === 'tv/auto' && M === 'PUT') {
    const b = await req.json(), d = await loadAuto(env);
    for (const k of ['on', 'auto', 'cooking', 'culture']) if (k in b) d.settings[k] = !!b[k];
    if ('max' in b) d.settings.max = Math.max(10, Math.min(500, Math.round(+b.max) || 150));
    await saveAuto(env, d); return json(d);
  }
  if (path === 'tv/auto/remove' && M === 'POST') {
    const { key } = await req.json(), d = await loadAuto(env);
    d.items = d.items.filter(x => x.key !== key); d.pending = d.pending.filter(x => x.key !== key);
    if (key && !d.blocked.includes(key)) d.blocked.push(String(key).slice(0, 120));
    d.blocked = d.blocked.slice(-5000); await saveAuto(env, d); return json(d);
  }
  if (path === 'tv/auto/approve' && M === 'POST') {
    const { key } = await req.json(), d = await loadAuto(env);
    const go = d.pending.filter(x => key === '*' || x.key === key);
    d.pending = d.pending.filter(x => !go.includes(x)); d.items.push(...go);
    if (d.items.length > d.settings.max) d.items = d.items.slice(d.items.length - d.settings.max);
    await saveAuto(env, d); return json(d);
  }
  if (path === 'tv/discover' && M === 'POST') return json(await discover(env));
  if (path === 'tv' && M === 'PUT') {
    const t = await req.json();
    const items = (Array.isArray(t.items) ? t.items : []).map(v => ({ id: String(v.id || ''), title: String(v.title || '').slice(0, 140), dur: Math.max(0, Math.min(86400, Math.round(Number(v.dur) || 0))) }))
      .filter(v => /^[\w-]{11}$/.test(v.id)).slice(0, 500);
    const tv = { name: String(t.name || 'Something Good TV').slice(0, 60), tagline: String(t.tagline || '').slice(0, 140), shuffle: !!t.shuffle, epoch: t.epoch && !isNaN(Date.parse(t.epoch)) ? t.epoch : now(), items, updated: now() };
    await env.BUCKET.put('tv.json', JSON.stringify(tv), { httpMetadata: { contentType: 'application/json' } });
    return json(tv);
  }
  if (path === 'orders') {
    // Kitchen screen refreshes every 15 s: use it to confirm any paid checkout Stripe hasn't reported yet.
    if (Date.now() - lastSweep > 30000) { lastSweep = Date.now(); await sweepPending(env, ctx).catch(e => console.error('order sweep', e)); }
    const st = url.searchParams.get('status');
    const pop = (url.searchParams.get('popup') || '').replace(/[^\w-]/g, '');
    const conds = [], args = [];
    if (pop) { conds.push('o.popup_id=?'); args.push(pop); }
    if (st === 'active') conds.push("o.status IN ('paid','preparing','ready')");
    else if (STATUSES.includes(st)) { conds.push('o.status=?'); args.push(st); }
    else conds.push("o.status!='pending'");
    const r = await env.DB.prepare(`SELECT o.*, c.name, c.phone, c.sms_ok, p.title AS popup_title FROM orders o JOIN customers c ON c.id=o.customer_id LEFT JOIN popups p ON p.id=o.popup_id
      WHERE ${conds.join(' AND ')} ORDER BY o.event_date, o.slot, o.created LIMIT 300`).bind(...args).all();
    return json(r.results.map(o => ({ ...o, items: JSON.parse(o.items), push: !!o.push })));
  }
  if ((m = path.match(/^orders\/([\w-]+)\/status$/)) && M === 'POST') {
    const { status } = await req.json();
    if (!STATUSES.includes(status)) return bad('bad status');
    const o = await env.DB.prepare('SELECT o.*, c.name, c.phone, c.sms_ok FROM orders o JOIN customers c ON c.id=o.customer_id WHERE o.id=?').bind(m[1]).first();
    if (!o) return bad('not found', 404);
    await env.DB.prepare('UPDATE orders SET status=?, updated=? WHERE id=?').bind(status, now(), o.id).run();
    const sent = { sms: false, push: false };
    if (status === 'ready') {
      const first = o.name.split(' ')[0];
      const msg = o.how === 'Ship' ? `${first}, your order has shipped.` : o.how === 'Delivery' ? `${first}, your order is ready and heading your way.` : `${first}, your order is ready for pickup.`;
      const [a, b] = await Promise.all([
        o.sms_ok ? sms(env, o.phone, `${env.BUSINESS_NAME}: ${msg} Reply STOP to opt out.`) : false,
        o.push ? notify(env, JSON.parse(o.push), { title: 'Your order is ready', body: msg, url: `/order.html?id=${o.id}` }) : false
      ]);
      sent.sms = !!a; sent.push = !!b;
    }
    return json({ ok: true, sent });
  }

  if (path === 'customers' && M === 'GET') {
    const q = `%${(url.searchParams.get('q') || '').trim()}%`;
    const r = await env.DB.prepare('SELECT * FROM customers WHERE name LIKE ?1 OR phone LIKE ?1 OR email LIKE ?1 ORDER BY COALESCE(last_order,created) DESC LIMIT 300').bind(q).all();
    return json(r.results);
  }
  if ((m = path.match(/^customers\/([\w-]+)$/))) {
    if (M === 'PATCH') {
      const b = await req.json();
      await env.DB.prepare('UPDATE customers SET notes=?, sms_ok=COALESCE(?,sms_ok) WHERE id=?').bind(String(b.notes ?? '').slice(0, 2000), b.smsOk == null ? null : (b.smsOk ? 1 : 0), m[1]).run();
      return json({ ok: true });
    }
    const c = await env.DB.prepare('SELECT * FROM customers WHERE id=?').bind(m[1]).first();
    if (!c) return bad('not found', 404);
    const o = await env.DB.prepare('SELECT id,items,total_cents,status,how,event_date,created FROM orders WHERE customer_id=? ORDER BY created DESC LIMIT 50').bind(m[1]).all();
    return json({ ...c, orders: o.results.map(x => ({ ...x, items: JSON.parse(x.items) })) });
  }
  if (path === 'customers.csv') {
    const r = await env.DB.prepare('SELECT name,phone,email,sms_ok,order_count,total_cents,created,last_order,notes FROM customers ORDER BY name').all();
    const cell = v => { let s = String(v ?? ''); if (/^[=@\t\r]|^[+\-](?!\d)/.test(s)) s = "'" + s; return /[",\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s; };
    const csv = ['name,phone,email,texts_ok,orders,total_spent,first_seen,last_order,notes',
      ...r.results.map(c => [c.name, c.phone, c.email, c.sms_ok ? 'yes' : 'no', c.order_count, (c.total_cents / 100).toFixed(2), c.created, c.last_order, c.notes].map(cell).join(','))].join('\n');
    const key = `exports/customers-${now().slice(0, 10)}.csv`;
    ctx.waitUntil(env.BUCKET.put(key, csv, { httpMetadata: { contentType: 'text/csv' } }));
    return json({ csv, savedTo: key });
  }
  if (path === 'stats') {
    const s = await env.DB.prepare(`SELECT
      (SELECT COUNT(*) FROM customers) customers,
      (SELECT COUNT(*) FROM orders WHERE status IN ('paid','preparing','ready')) active,
      (SELECT COALESCE(SUM(total_cents),0) FROM orders WHERE status IN ('paid','preparing','ready','done') AND created >= date('now','-30 days')) sales30`).first();
    return json(s);
  }
  return bad('not found', 404);
}

// ---------- kitchen open / closed ----------
async function kitchenState(env) {
  const o = await env.BUCKET.get('kitchen.json');
  return o ? o.json() : { open: true, message: '' };
}

// ---------- oils shop ----------
async function getShop(env, url) {
  const o = await env.BUCKET.get('shop.json');
  if (o) return o.json();
  return (await env.ASSETS.fetch(new Request(new URL('/shop.json', url)))).json();
}
function validateShop(shop) {
  if (!Array.isArray(shop?.library) || !Array.isArray(shop?.signatures) || !shop.hair) throw new Error('Shop data is incomplete.');
  for (const s of shop.signatures) {
    const sum = s.f.reduce((a, x) => a + Number(x[1]), 0);
    if (Math.abs(sum - 100) > 0.05) throw new Error(`${s.name}: concentrate adds up to ${sum}%, not 100%.`);
    const c = Blend.check(Blend.perfume(s, shop), 'perfume', shop);
    if (!c.ok) throw new Error(`${s.name}: ${c.issues.join('; ')}`);
    if (!(Number(s.price) > 0)) throw new Error(`${s.name}: needs a price.`);
  }
  for (const g of shop.goods || []) if (!g.id || !g.name || !(Number(g.price) > 0)) throw new Error(`${g.name || 'A product'}: needs a name and price.`);
}
async function shopCheckout(req, env, url) {
  if (!env.STRIPE_SECRET) return bad('payments not set up', 503);
  const b = await req.json(), shop = await getShop(env, url), L = Blend.index(shop);
  const items = [];
  for (const l of (b.items || []).slice(0, 40)) {
    const qty = Math.min(Math.max(parseInt(l.qty) || 0, 0), 20);
    if (!qty) continue;
    if (l.t === 'sig') {
      const s = shop.signatures.find(x => x.id === l.id);
      if (!s) return bad('A fragrance in your bag is no longer available.');
      const formula = Blend.perfume(s, shop);
      if (!Blend.check(formula, 'perfume', shop).ok) return bad(`${s.name} is unavailable right now.`);
      items.push({ id: s.id, name: s.name, size: shop.perfumeSize, qty, cents: Math.round(s.price * 100), kind: 'perfume', formula, cure: shop.cureDays.perfume });
    } else if (l.t === 'hair') {
      const c = l.cfg || {};
      const isButter = c.product === 'butter';
      const carriers = [...new Set(c.carriers || [])].filter(id => L[id]?.type === 'carrier' && L[id].hair);
      const butters = [...new Set(c.butters || [])].filter(id => L[id]?.type === 'butter');
      if (isButter) {
        if (!butters.length || butters.length > (shop.hair.maxButters || 2) || carriers.length > (shop.hair.maxButterOils || 2)) return bad('Pick one or two butters and up to two oils.');
      } else if (!carriers.length || carriers.length > shop.hair.maxCarriers) return bad('Pick one to three carrier oils.');
      let scent = null;
      if (c.scent?.kind === 'sig' && shop.signatures.some(s => s.id === c.scent.id)) scent = { kind: 'sig', id: c.scent.id };
      else if (c.scent?.kind === 'eo') {
        const ids = [...new Set(c.scent.ids || [])].filter(id => shop.hair.eoChoices.includes(id));
        if (!ids.length || ids.length > shop.hair.maxEos) return bad('Pick one to three essential oils.');
        scent = { kind: 'eo', ids };
      }
      const cfg = { product: isButter ? 'butter' : 'oil', butters, carriers, strength: [0, 1, 2].includes(c.strength) ? c.strength : 1, scent };
      const formula = isButter ? Blend.butter(cfg, shop) : Blend.hair(cfg, shop), chk = Blend.check(formula, 'hair', shop);
      if (!chk.ok) return bad('That blend is too strong: ' + chk.issues[0]);
      const scentName = scent ? (scent.kind === 'sig' ? shop.signatures.find(s => s.id === scent.id).name : scent.ids.map(id => L[id].name).join(' + ')) + ' · ' + shop.hair.strengths[cfg.strength][0] : 'Unscented';
      items.push({ id: isButter ? 'butter' : 'hair', name: isButter ? 'Custom hair butter' : 'Custom hair oil', size: isButter ? shop.hair.butterSize : shop.hair.size, qty,
        kind: 'hair', formula, cure: shop.cureDays[isButter ? 'butter' : 'hair'] || 2,
        cents: Math.round(((isButter ? shop.hair.butterBase : shop.hair.base) + [...butters, ...carriers].reduce((a, id) => a + (L[id].add || 0), 0)) * 100),
        opt: [...butters, ...carriers].map(id => L[id].name).join(' + ') + ' · ' + scentName });
    } else if (l.t === 'good') {
      const g = (shop.goods || []).find(x => x.id === l.id);
      if (!g || !(g.price > 0)) return bad('A product in your bag is no longer available.');
      items.push({ id: g.id, name: g.name, size: g.size, qty, cents: Math.round(g.price * 100), kind: 'good' });
    } else if (l.t === 'consult') {
      const s = v => String(v || '').slice(0, 200);
      items.push({ id: 'consult', name: shop.consult.name, size: 'Session', qty: 1, cents: Math.round(shop.consult.price * 100), kind: 'consult',
        opt: [s(l.love) && 'Loves: ' + s(l.love), s(l.avoid) && 'Avoids: ' + s(l.avoid), s(l.for) && 'For: ' + s(l.for)].filter(Boolean).join(' · ') });
    }
  }
  if (!items.length) return bad('Your bag is empty.');
  const name = String(b.customer?.name || '').trim().slice(0, 80), phone = e164(b.customer?.phone);
  if (!name || !phone) return bad('Name and a 10-digit phone number are needed.');
  const email = String(b.customer?.email || '').trim().slice(0, 120) || null, smsOk = b.customer?.smsOk ? 1 : 0;
  const ship = b.fulfillment?.kind === 'ship';
  let popupId = null, date = null;
  if (!ship) {
    const pu = await env.DB.prepare("SELECT id,date FROM popups WHERE id=? AND status='open'").bind(b.fulfillment?.popup || '').first();
    if (!pu) return bad('Pick a pop-up for pickup, or choose shipping.');
    popupId = pu.id; date = pu.date;
  }
  const t = now();
  let cust = await env.DB.prepare('SELECT id FROM customers WHERE phone=?').bind(phone).first();
  if (cust) await env.DB.prepare('UPDATE customers SET name=?, email=COALESCE(?,email), sms_ok=? WHERE id=?').bind(name, email, smsOk, cust.id).run();
  else { cust = { id: uid() }; await env.DB.prepare('INSERT INTO customers (id,name,phone,email,sms_ok,created) VALUES (?,?,?,?,?,?)').bind(cust.id, name, phone, email, smsOk, t).run(); }
  const shipCents = ship ? Math.round(shop.shipping.price * 100) : 0;
  const total = items.reduce((a, i) => a + i.cents * i.qty, 0) + shipCents;
  const id = uid();
  await env.DB.prepare(`INSERT INTO orders (id,customer_id,kind,popup_id,slot,items,total_cents,status,how,event_date,created,updated) VALUES (?,?,'shop',?,NULL,?,?,'pending',?,?,?,?)`)
    .bind(id, cust.id, popupId, JSON.stringify(items), total, ship ? 'Ship' : 'Pickup', date, t, t).run();
  const f = new URLSearchParams({ mode: 'payment', client_reference_id: id, 'metadata[order_id]': id, expires_at: String(Math.floor(Date.now() / 1000) + 1860),
    success_url: `${url.origin}/order.html?id=${id}&paid=1`, cancel_url: `${url.origin}/shop.html` });
  if (email) f.set('customer_email', email);
  items.forEach((i, n) => {
    f.set(`line_items[${n}][quantity]`, i.qty);
    f.set(`line_items[${n}][price_data][currency]`, 'usd');
    f.set(`line_items[${n}][price_data][unit_amount]`, i.cents);
    f.set(`line_items[${n}][price_data][product_data][name]`, `${i.name} (${[i.size, i.opt].filter(Boolean).join(' · ')})`.slice(0, 250));
  });
  if (ship) {
    f.set('shipping_address_collection[allowed_countries][0]', 'US');
    f.set('shipping_options[0][shipping_rate_data][type]', 'fixed_amount');
    f.set('shipping_options[0][shipping_rate_data][fixed_amount][amount]', shipCents);
    f.set('shipping_options[0][shipping_rate_data][fixed_amount][currency]', 'usd');
    f.set('shipping_options[0][shipping_rate_data][display_name]', shop.shipping.label);
  }
  let r, s;
  try {
    r = await fetch('https://api.stripe.com/v1/checkout/sessions', { method: 'POST', body: f, headers: { authorization: 'Bearer ' + env.STRIPE_SECRET, 'content-type': 'application/x-www-form-urlencoded' } });
    s = await r.json();
  } catch (e) { r = { ok: false }; s = String(e); }
  if (!r.ok) {
    console.error(s);
    await env.DB.prepare("UPDATE orders SET status='cancelled', updated=? WHERE id=?").bind(now(), id).run();
    return bad('Payment could not start. Please try again.', 502);
  }
  await env.DB.prepare('UPDATE orders SET stripe_session=? WHERE id=?').bind(s.id, id).run();
  return json({ id, url: s.url });
}

// ---------- Something Good TV ----------
async function getTv(env, url, ctx) {
  const o = await env.BUCKET.get('tv.json');
  const tv = o ? await o.json() : await (await env.ASSETS.fetch(new Request(new URL('/tv.json', url)))).json();
  const auto = await loadAuto(env);
  // Curated programming (KC hip hop, cooking, free movies) first, then approved finds.
  const cur = await curatedFor(env, ctx, auto.blocked).catch(e => { console.error('curated', e); return []; });
  const have = new Set(cur.map(x => x.key));
  tv.auto = [...cur, ...publicAuto(auto).filter(x => !have.has(x.key))];
  return tv;
}

// ---------- SMS (Twilio) ----------
async function sms(env, to, body) {
  if (!to || !env.TWILIO_SID || !env.TWILIO_TOKEN || !env.TWILIO_FROM) return false;
  const r = await fetch(`https://api.twilio.com/2010-04-01/Accounts/${env.TWILIO_SID}/Messages.json`, {
    method: 'POST', body: new URLSearchParams({ To: to, From: env.TWILIO_FROM, Body: body }),
    headers: { authorization: 'Basic ' + btoa(`${env.TWILIO_SID}:${env.TWILIO_TOKEN}`) }
  });
  if (!r.ok) console.error('twilio', await r.text());
  return r.ok;
}

// ---------- Phone-alert keys ----------
// If VAPID keys aren't set as Worker secrets, the Worker makes its own pair once and keeps it in D1.
// INSERT OR IGNORE makes the first pair win, so every server uses the same keys.
let VAPID_KEYS = null;
async function withKeys(env) {
  if (env.VAPID_PUBLIC && env.VAPID_PRIVATE_JWK) return env;
  if (!VAPID_KEYS) {
    await env.DB.prepare('CREATE TABLE IF NOT EXISTS app_keys (k TEXT PRIMARY KEY, v TEXT NOT NULL)').run();
    let row = await env.DB.prepare("SELECT v FROM app_keys WHERE k='vapid'").first();
    if (!row) {
      const kp = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify']);
      const pair = { pub: b64u(await crypto.subtle.exportKey('raw', kp.publicKey)), jwk: JSON.stringify(await crypto.subtle.exportKey('jwk', kp.privateKey)) };
      await env.DB.prepare("INSERT OR IGNORE INTO app_keys (k, v) VALUES ('vapid', ?)").bind(JSON.stringify(pair)).run();
      row = await env.DB.prepare("SELECT v FROM app_keys WHERE k='vapid'").first();
    }
    VAPID_KEYS = JSON.parse(row.v);
  }
  return Object.assign(Object.create(env), { VAPID_PUBLIC: VAPID_KEYS.pub, VAPID_PRIVATE_JWK: VAPID_KEYS.jwk });
}

// ---------- Web Push (VAPID, payload-free; the service worker fetches the note) ----------
const b64u = buf => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
async function notify(env, sub, note) {
  if (!env.VAPID_PUBLIC || !env.VAPID_PRIVATE_JWK) return false;
  await env.DB.prepare('INSERT OR REPLACE INTO notices (endpoint,title,body,url,created) VALUES (?,?,?,?,?)').bind(sub.endpoint, note.title, note.body, note.url, now()).run();
  const key = await crypto.subtle.importKey('jwk', JSON.parse(env.VAPID_PRIVATE_JWK), { name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign']);
  const enc = o => b64u(new TextEncoder().encode(JSON.stringify(o)));
  const unsigned = enc({ typ: 'JWT', alg: 'ES256' }) + '.' + enc({ aud: new URL(sub.endpoint).origin, exp: Math.floor(Date.now() / 1000) + 43200, sub: env.VAPID_SUBJECT });
  const sig = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, key, new TextEncoder().encode(unsigned));
  const r = await fetch(sub.endpoint, { method: 'POST', headers: { TTL: '86400', Urgency: 'high', authorization: `vapid t=${unsigned}.${b64u(sig)}, k=${env.VAPID_PUBLIC}` } });
  return r.ok;
}
