// Bump VERSION whenever app files change so phones pick up the update.
const VERSION = 'mgh-v13';
const SHELL = ['./', 'manifest.webmanifest', 'blend.js', 'social.js', 'shop.json', 'tv.json', 'channel-player.js', 'order-tracker.js', 'menu.json', 'hero.jpg', 'icons/icon-192.png', 'icons/icon-512.png'];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(VERSION).then(c => c.addAll(SHELL)).then(() => self.skipWaiting()));
});
self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(keys => Promise.all(keys.filter(k => k !== VERSION).map(k => caches.delete(k)))).then(() => self.clients.claim()));
});

// Cloudflare serves /page.html as /page; Safari refuses redirected responses for navigations, so rebuild them.
const clean = r => r.redirected ? r.blob().then(b => new Response(b, { status: r.status, headers: r.headers })) : r;
const put = async (req, res) => { res = await clean(res); if (res.ok) { const c = res.clone(); caches.open(VERSION).then(x => x.put(req, c)); } return res; };
self.addEventListener('fetch', e => {
  const req = e.request, url = new URL(req.url);
  if (req.method !== 'GET' || url.origin !== location.origin) return;
  if (url.pathname.startsWith('/api/admin') || url.pathname.endsWith('kitchen.html')) return; // never cache admin
  // Live data and pages: network first, fall back to the last copy when offline.
  if (req.mode === 'navigate' || url.pathname.startsWith('/api/')) {
    e.respondWith(fetch(req).then(r => put(req, r)).catch(() => caches.match(req, { ignoreSearch: req.mode === 'navigate' }).then(r => r || caches.match('./'))));
    return;
  }
  // Photos and static files: cache first.
  e.respondWith(caches.match(req).then(hit => hit || fetch(req).then(r => put(req, r))));
});

// Push: the server sends an empty push; we fetch the note for this device.
self.addEventListener('push', e => {
  e.waitUntil((async () => {
    let note = { title: 'My Gifted Hands Catering', body: 'Your order has an update.', url: '/order.html' };
    try {
      const sub = await self.registration.pushManager.getSubscription();
      const r = await fetch('/api/push/note?e=' + encodeURIComponent(sub?.endpoint || ''), { cache: 'no-store' });
      if (r.ok) note = await r.json();
    } catch (err) {}
    await self.registration.showNotification(note.title, {
      body: note.body, icon: 'icons/icon-192.png', badge: 'icons/icon-192.png',
      tag: 'order', renotify: true, requireInteraction: true, vibrate: [200, 100, 200], data: { url: note.url }
    });
  })());
});
self.addEventListener('notificationclick', e => {
  e.notification.close();
  const url = new URL(e.notification.data?.url || '/', location.origin).href;
  e.waitUntil(clients.matchAll({ type: 'window', includeUncontrolled: true }).then(list => {
    const w = list.find(c => c.url === url);
    return w ? w.focus() : clients.openWindow(url);
  }));
});
