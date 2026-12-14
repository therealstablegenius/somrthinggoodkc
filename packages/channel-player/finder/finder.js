// channel-player finder — fills a channel with videos that may legally be shown.
// Works in Cloudflare Workers, Node 18+, Deno or Bun (needs global fetch). Storage is any object with
// get(key) → {json()} | null and put(key, string), e.g. an R2 bucket. See README for configure().
// Runs on a schedule (and on demand from the admin) to fill the channel with cooking and culture videos
// that may legally be shown:
//   · Internet Archive: only public-domain or Creative Commons BY / BY-SA / BY-ND items (no NonCommercial,
//     because this is a business site). Played unmodified, with the creator and license credited on screen.
//   · YouTube (optional, needs YOUTUBE_API_KEY): only videos whose owners allow embedding, played through
//     YouTube's own player so views and ads stay with the creator. Safe-search strict, no age-restricted videos.
// Found videos go straight into the rotation when "auto" is on (default), or wait for approval when it's off.
// Anything removed in the admin is blocked forever.

let KEY = 'channel-finder.json';
export let TOPICS = {
  cooking: ['soul food cooking', 'southern cooking recipe', 'barbecue smoking ribs', 'cajun creole cooking', 'caribbean cooking',
    'west african cooking', 'baking from scratch', 'homemade desserts', 'cooking show', 'kitchen techniques'],
  culture: ['black history documentary', 'kansas city jazz history', 'gospel music history', 'african american culture',
    'jazz documentary', 'black artists documentary', 'community history documentary', 'harlem renaissance']
};
let IA_Q = {
  cooking: '(subject:(cooking OR cookery OR recipes OR food OR baking OR barbecue) OR title:(cooking OR recipe OR kitchen))',
  culture: '(subject:("african americans" OR "black history" OR jazz OR gospel OR "civil rights" OR blues) OR title:(jazz OR gospel OR "black history"))'
};
let BLOCK = /\b(rants?|sermons?|preach\w*|pastor|prophec\w*|revelation|end times|new world|illuminati|surveillance|vaccin\w*|ayurved\w*|cure|nwo|qanon|militia|extremis\w*|hate|racis\w*|nazi|klan|anderson|infowars|prank|nsfw|sexy|sex|nude|drunk|fight|guns?|kill|murder|horror|scary|gore|politic\w*|trump|biden|election|pizzagate|conspiracy|occult|explicit|xxx|onlyfans|giveaway|crypto|scam|reaction|mukbang|full movie|s\d\de\d\d|episode \d+|tv show rip)\b/i;
const OK_LICENSE = u => /publicdomain|creativecommons\.org\/(licenses\/(by|by-sa|by-nd)\/|publicdomain)/i.test(u || '') && !/-nc|\/nc/i.test(u || '');
const licName = u => /publicdomain/i.test(u) ? 'Public domain' : 'CC ' + ((u.match(/licenses\/([a-z-]+)\//i) || [])[1] || '').toUpperCase();

// A find must actually be about the topic: its title or subjects have to name it.
let ON_TOPIC = {
  cooking: /\b(cook\w*|recipes?|kitchen|bak(e|ed|ing)|chef|food|meals?|bbq|barbecue|grill\w*|smok(ed|ing)|soul food|gumbo|jambalaya|cornbread|biscuits?|greens|ribs|brisket|fried chicken|catfish|pies?|cakes?|cobbler|desserts?|bread|soups?|stews?|cuisine|pork|chops|chicken|beef|shrimp|fish|rice|beans|mac (and|&) cheese|yams?|sweet potato\w*|collards?|oxtails?|wings|sauce|seasoning|dinner|breakfast|brunch)\b/i,
  culture: /\b(jazz|gospel|blues|black history|african[- ]americans?|civil rights|harlem|negro leagues?|soul music|spirituals|juneteenth|kansas city|18th (and|&) vine|black (artists?|culture|music|families|communit\w+)|hbcus?)\b/i
};
export const onTopic = (cat, ...text) => ON_TOPIC[cat]?.test(text.filter(Boolean).join(' ')) || false;

let UA = 'channel-player-finder/1.0';
/**
 * Customize for your project. Each topic needs: youtube (search phrases), archive (Archive search clause),
 * match (RegExp a title/subject must hit). Example in README.
 */
export function configure({ key, topics, block, userAgent } = {}) {
  if (key) KEY = key;
  if (userAgent) UA = userAgent;
  if (block) BLOCK = block;
  if (topics) {
    TOPICS = {}; IA_Q = {}; ON_TOPIC = {};
    for (const [name, t] of Object.entries(topics)) { TOPICS[name] = t.youtube || []; IA_Q[name] = t.archive || `title:(${name})`; ON_TOPIC[name] = t.match || new RegExp(name, 'i'); }
  }
}

export async function loadAuto(env) {
  const o = await env.BUCKET.get(KEY);
  const d = o ? await o.json() : {};
  return {
    settings: { on: true, auto: false, max: 150, ...Object.fromEntries(Object.keys(TOPICS).map(t => [t, true])), ...(d.settings || {}) },
    items: d.items || [], pending: d.pending || [], blocked: d.blocked || [], last: d.last || null, lockAt: d.lockAt || null
  };
}
export async function saveAuto(env, d) {
  await env.BUCKET.put(KEY, JSON.stringify(d), { httpMetadata: { contentType: 'application/json' } });
}

const dur8601 = s => { const m = (s || '').match(/P(?:(\d+)D)?T?(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?/); return m ? (+m[1] || 0) * 86400 + (+m[2] || 0) * 3600 + (+m[3] || 0) * 60 + (+m[4] || 0) : 0; };
const durIA = s => { if (!s) return 0; if (/^\d+(\.\d+)?$/.test(s)) return Math.round(+s); const p = String(s).split(':').map(Number); return p.reduce((a, x) => a * 60 + (x || 0), 0); };
const pick = (a, n, seed) => { const b = [...a]; let s = seed >>> 0 || 7; for (let i = b.length - 1; i > 0; i--) { s = (s * 1664525 + 1013904223) >>> 0; const j = s % (i + 1); [b[i], b[j]] = [b[j], b[i]]; } return b.slice(0, n); };

async function fromArchive(cat, seen, want) {
  const out = [];
  const q = `${IA_Q[cat]} AND mediatype:movies AND (licenseurl:*publicdomain* OR licenseurl:*creativecommons*) AND NOT licenseurl:*-nc* AND NOT collection:(tvarchive OR television)`;
  const page = 1 + Math.floor(Math.random() * 4);
  const u = `https://archive.org/advancedsearch.php?q=${encodeURIComponent(q)}&fl[]=identifier&fl[]=title&fl[]=licenseurl&rows=40&page=${page}&sort[]=downloads+desc&output=json`;
  const r = await fetch(u, { headers: { 'user-agent': UA } });
  if (!r.ok) throw new Error('archive search ' + r.status);
  const docs = (await r.json()).response?.docs || [];
  let looked = 0; // each lookup is one outside request; the free plan allows 50 per run
  for (const d of docs) {
    if (out.length >= want || looked >= 10) break;
    const key = 'ia:' + d.identifier;
    if (seen.has(key) || BLOCK.test(d.title || '') || (d.licenseurl && !OK_LICENSE(d.licenseurl))) continue;
    looked++;
    let m = null;
    try { m = await (await fetch('https://archive.org/metadata/' + encodeURIComponent(d.identifier))).json(); } catch (e) { continue; }
    const md = m?.metadata || {};
    const lic = md.licenseurl || d.licenseurl;
    if (!m || !OK_LICENSE(lic) || md.noindex === 'true' || m.is_dark) continue;
    const title = String(Array.isArray(md.title) ? md.title[0] : md.title || d.title || '').trim();
    const subj = [].concat(md.subject || []).join(' ');
    if (!title || BLOCK.test(title) || BLOCK.test(subj) || BLOCK.test(String(md.description || '').slice(0, 600)) || !onTopic(cat, title, subj)) continue;
    const f = (m.files || []).filter(x => /\.mp4$/i.test(x.name) && !/\.ia\.mp4$/i.test(x.name) && x.source !== 'metadata')
      .sort((a, b) => (+a.size || 9e12) - (+b.size || 9e12))[0];
    const dur = durIA(f?.length || md.runtime);
    if (!f || dur < 120 || dur > 4 * 3600) continue;
    seen.add(key);
    out.push({
      key, src: 'ia', title: title.slice(0, 140), dur, cat,
      url: `https://archive.org/download/${encodeURIComponent(d.identifier)}/${f.name.split('/').map(encodeURIComponent).join('/')}`,
      link: 'https://archive.org/details/' + d.identifier,
      credit: String(Array.isArray(md.creator) ? md.creator[0] : md.creator || 'Internet Archive').slice(0, 80),
      license: licName(lic), licenseUrl: lic
    });
  }
  return out;
}

async function fromYouTube(env, cat, seen, want, seed) {
  if (!env.YOUTUBE_API_KEY) return [];
  const out = [];
  for (const topic of pick(TOPICS[cat], 2, seed)) {
    const s = new URLSearchParams({ part: 'snippet', type: 'video', q: topic, maxResults: '20', videoEmbeddable: 'true', videoSyndicated: 'true',
      safeSearch: 'strict', videoDuration: 'medium', relevanceLanguage: 'en', regionCode: 'US', key: env.YOUTUBE_API_KEY });
    const r = await fetch('https://www.googleapis.com/youtube/v3/search?' + s);
    if (!r.ok) throw new Error('youtube search ' + r.status);
    const ids = ((await r.json()).items || []).map(x => x.id?.videoId).filter(id => id && !seen.has('yt:' + id));
    if (!ids.length) continue;
    const v = await (await fetch('https://www.googleapis.com/youtube/v3/videos?' + new URLSearchParams({ part: 'snippet,contentDetails,status', id: ids.join(','), key: env.YOUTUBE_API_KEY }))).json();
    for (const x of v.items || []) {
      if (out.length >= want) return out;
      const sn = x.snippet || {}, cd = x.contentDetails || {}, st = x.status || {};
      const dur = dur8601(cd.duration);
      if (!st.embeddable || st.privacyStatus !== 'public' || cd.contentRating?.ytRating === 'ytAgeRestricted' || sn.liveBroadcastContent !== 'none') continue;
      if (cd.regionRestriction?.blocked?.includes('US') || (cd.regionRestriction?.allowed && !cd.regionRestriction.allowed.includes('US'))) continue;
      if (seen.has('yt:' + x.id) || BLOCK.test(sn.title || '') || BLOCK.test((sn.description || '').slice(0, 400)) || !onTopic(cat, sn.title, (sn.tags || []).join(' ')) || dur < 180 || dur > 3 * 3600) continue;
      seen.add('yt:' + x.id);
      out.push({ key: 'yt:' + x.id, src: 'yt', id: x.id, title: String(sn.title).slice(0, 140), dur, cat,
        link: 'https://www.youtube.com/watch?v=' + x.id, credit: String(sn.channelTitle || '').slice(0, 80),
        license: st.license === 'creativeCommon' ? 'CC BY' : 'YouTube embed' });
    }
  }
  return out;
}

export async function discover(env) {
  const d = await loadAuto(env);
  const S = d.settings;
  if (!S.on) return d;
  const seen = new Set([...d.items, ...d.pending].map(x => x.key).concat(d.blocked));
  const cats = Object.keys(TOPICS).filter(c => S[c] !== false);
  const found = [], errors = [];
  const seed = Math.floor(Date.now() / 36e5);
  for (const c of cats) {
    try { found.push(...await fromArchive(c, seen, 4)); } catch (e) { errors.push(String(e.message || e)); }
    try { found.push(...await fromYouTube(env, c, seen, 6, seed + c.length)); } catch (e) { errors.push(String(e.message || e)); }
    found.forEach(x => seen.add(x.key));
  }
  const stamp = new Date().toISOString();
  found.forEach(x => (x.added = stamp));
  if (S.auto) d.items.push(...found); else d.pending.push(...found);
  // keep the pool fresh: oldest auto picks rotate out past the cap
  if (d.items.length > S.max) d.items = d.items.slice(d.items.length - S.max);
  d.pending = d.pending.slice(-200);
  d.last = { at: stamp, found: found.length, youtube: !!env.YOUTUBE_API_KEY, errors: errors.slice(0, 3) };
  await saveAuto(env, d);
  return d;
}

// No cron slot needed: the TV page's own visits start a search when the last one is over 6 hours old.
// A lock in R2 keeps two visitors from starting it at once.
export async function maybeDiscover(env) {
  const d = await loadAuto(env);
  if (!d.settings.on) return;
  const last = Date.parse(d.last?.at || 0), lock = Date.parse(d.lockAt || 0), now = Date.now();
  const wait = d.last && !d.last.found ? 15 * 6e4 : 6 * 36e5; // an empty run retries in 15 minutes
  if (now - last < wait || now - lock < 10 * 6e4) return;
  d.lockAt = new Date().toISOString(); await saveAuto(env, d);
  await discover(env);
}

// Public view for the player: only what's needed to play and credit.
export function publicAuto(d) {
  if (!d.settings.on) return [];
  return d.items.filter(x => !BLOCK.test(x.title || '') && !BLOCK.test(x.credit || '')).map(({ key, src, id, url, title, dur, credit, license, licenseUrl, link }) => ({ key, src, id, url, title, dur, credit, license, licenseUrl, link }));
}
