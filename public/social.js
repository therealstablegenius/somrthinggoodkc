/* Social testimonials wall: official platform embeds of real customer posts.
   Comments happen on each platform; every card links out to comment and offers sharing. */
(function (g) {
  const P = {
    tiktok: { name: 'TikTok', re: /tiktok\.com\/.*\/video\/(\d+)|tiktok\.com\/.*\/photo\/(\d+)/, script: 'https://www.tiktok.com/embed.js' },
    instagram: { name: 'Instagram', re: /instagram\.com\/(p|reel|tv)\/([\w-]+)/, script: 'https://www.instagram.com/embed.js' },
    facebook: { name: 'Facebook', re: /(facebook\.com|fb\.watch)\// },
    x: { name: 'X', re: /(twitter|x)\.com\/\w+\/status\/(\d+)/, script: 'https://platform.twitter.com/widgets.js' },
    youtube: { name: 'YouTube', re: /(youtube\.com\/(watch\?v=|shorts\/|live\/)|youtu\.be\/)([\w-]{11})/ },
    threads: { name: 'Threads', re: /threads\.(net|com)\/@[\w.]+\/post\/([\w-]+)/, script: 'https://www.threads.net/embed.js' }
  };
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  function kind(url) { for (const [k, v] of Object.entries(P)) if (v.re.test(url)) return k; return null; }
  function embed(url, k) {
    const m = url.match(P[k].re) || [];
    switch (k) {
      case 'tiktok': return `<blockquote class="tiktok-embed" cite="${esc(url)}" data-video-id="${esc(m[1] || m[2] || '')}" style="max-width:605px;min-width:280px;margin:0"><section></section></blockquote>`;
      case 'instagram': return `<blockquote class="instagram-media" data-instgrm-permalink="${esc(url)}" data-instgrm-version="14" style="max-width:540px;min-width:280px;width:100%;margin:0"></blockquote>`;
      case 'facebook': {
        const video = /\/videos\/|\/reel\/|fb\.watch/.test(url);
        return `<iframe title="Facebook post" src="https://www.facebook.com/plugins/${video ? 'video' : 'post'}.php?href=${encodeURIComponent(url)}&show_text=true&width=500" width="100%" height="${video ? 480 : 560}" style="border:0;overflow:hidden;max-width:500px" scrolling="no" allowfullscreen allow="encrypted-media; picture-in-picture; web-share" loading="lazy"></iframe>`;
      }
      case 'x': return `<blockquote class="twitter-tweet" data-dnt="true" data-theme="dark"><a href="${esc(url.replace('x.com', 'twitter.com'))}"></a></blockquote>`;
      case 'youtube': return `<iframe title="YouTube video" src="https://www.youtube-nocookie.com/embed/${esc(m[3])}" width="100%" style="aspect-ratio:${/shorts/.test(url) ? '9/16' : '16/9'};border:0;max-width:540px" allow="encrypted-media; picture-in-picture; web-share" allowfullscreen loading="lazy"></iframe>`;
      case 'threads': return `<blockquote class="text-post-media" data-text-post-permalink="${esc(url)}" data-text-post-version="0" style="max-width:540px;min-width:270px;width:100%;margin:0"><a href="${esc(url)}">View on Threads</a></blockquote>`;
    }
    return '';
  }
  const loaded = {};
  function loadScripts(ks) {
    for (const k of ks) {
      const src = P[k].script;
      if (!src) continue;
      if (loaded[src]) { // re-scan for new posts
        try { if (k === 'instagram') g.instgrm?.Embeds.process(); if (k === 'x') g.twttr?.widgets.load(); } catch (e) {}
        continue;
      }
      loaded[src] = true;
      const s = document.createElement('script');
      s.async = true; s.src = src; document.body.append(s);
    }
  }
  function shareLinks(url) {
    const u = encodeURIComponent(url);
    return [['Facebook', `https://www.facebook.com/sharer/sharer.php?u=${u}`], ['X', `https://twitter.com/intent/tweet?url=${u}`],
      ['WhatsApp', `https://wa.me/?text=${u}`], ['Email', `mailto:?subject=${encodeURIComponent('Check this out')}&body=${u}`]];
  }
  function mount(el, posts, opts = {}) {
    const list = (posts || []).map(p => ({ ...p, k: kind(p.url) })).filter(p => p.k);
    el.hidden = !list.length;
    if (!list.length) return;
    el.querySelector('[data-social-grid]').innerHTML = list.map((p, i) => `
      <article class="soc-card">
        <div class="soc-top"><span class="soc-badge soc-${p.k}">${P[p.k].name}</span>${p.name ? `<b>${esc(p.name)}</b>` : ''}</div>
        ${p.quote ? `<p class="soc-quote">“${esc(p.quote)}”</p>` : ''}
        <div class="soc-embed">${embed(p.url, p.k)}</div>
        <div class="soc-acts">
          <a class="soc-btn" href="${esc(p.url)}" target="_blank" rel="noopener">Comment on ${P[p.k].name}</a>
          <button class="soc-btn" type="button" data-share="${i}">Share</button>
        </div>
        <div class="soc-share" id="soc-share-${i}" hidden>${shareLinks(p.url).map(([n, h]) => `<a href="${esc(h)}" target="_blank" rel="noopener">${n}</a>`).join('')}<button type="button" data-copy="${i}">Copy link</button></div>
      </article>`).join('');
    el.addEventListener('click', async e => {
      const s = e.target.closest('[data-share]'), c = e.target.closest('[data-copy]');
      if (s) {
        const p = list[s.dataset.share];
        try { if (navigator.share) { await navigator.share({ url: p.url, title: opts.title || 'Something Good' }); return; } } catch (err) {}
        const box = el.querySelector('#soc-share-' + s.dataset.share); box.hidden = !box.hidden;
      }
      if (c) { try { await navigator.clipboard.writeText(list[c.dataset.copy].url); c.textContent = 'Copied'; } catch (err) { c.textContent = 'Copy blocked'; } }
    });
    // embeds load only when the wall scrolls into view
    const io = new IntersectionObserver(es => { if (es.some(x => x.isIntersecting)) { io.disconnect(); loadScripts([...new Set(list.map(p => p.k))]); } }, { rootMargin: '400px' });
    io.observe(el);
  }
  g.SocialWall = { mount, kind, platforms: P };
})(window);
