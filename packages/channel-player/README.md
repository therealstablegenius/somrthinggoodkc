# channel-player

A drop-in **24/7 live-TV channel** for any website. It plays a lineup of YouTube videos, video files (MP4/WebM) and HLS streams on one shared clock, so every viewer sees the same show at the same moment, like a broadcast channel. It comes with an "Up next" guide, an ON AIR badge, a tap-for-sound button, on-screen credits and automatic skipping of broken videos.

There's no build step and no dependencies. It's one JavaScript file and works with plain HTML, React, Vue, Svelte or anything else that renders HTML.

An optional **finder** (`finder/finder.js`) fills the channel with videos that may legally be shown. It searches the Internet Archive for public-domain and Creative Commons items (no NonCommercial ones) and, if you give it a key, YouTube for videos whose owners allow embedding. Finds wait for your approval by default.

---

## 1. Add it to a project

Pick one:

- **Copy the folder.** Put `channel-player/` anywhere in your repo.
- **npm from a local path:** `npm install ./path/to/channel-player`
- **Its own repo** (recommended once you reuse it a lot): push this folder to e.g. `therealstablegenius/channel-player`, then `npm install github:therealstablegenius/channel-player`. If that repo is public, any page can also load it from jsDelivr:
  `https://cdn.jsdelivr.net/gh/therealstablegenius/channel-player@main/src/channel-player.js`

## 2. Put a channel on a page

```html
<script type="module" src="channel-player/src/channel-player.js"></script>

<channel-player src="/channel.json" name="My Channel" logo="/logo.png"></channel-player>
```

With a bundler or npm: `import 'channel-player';` then use `<channel-player>` in your markup. In React, write `<channel-player src="/channel.json" />` the same way.

## 3. The channel file

`src` points to JSON (a static file or an API route):

```json
{
  "name": "My Channel",
  "epoch": "2026-01-01T00:00:00Z",
  "shuffle": false,
  "items": [
    { "youtube": "VIDEO_ID", "title": "Episode 1", "dur": 1320 },
    { "url": "/videos/intro.mp4", "title": "Intro", "dur": 95 },
    { "hls": "https://cdn.example.com/live/master.m3u8", "title": "Live", "dur": 3600, "live": true }
  ],
  "auto": [
    { "url": "https://archive.org/download/ID/FILE.mp4", "title": "A public-domain film", "dur": 600,
      "credit": "Prelinger Archives", "license": "Public domain",
      "licenseUrl": "https://creativecommons.org/publicdomain/mark/1.0/", "link": "https://archive.org/details/ID" }
  ]
}
```

- `items` are **your** videos. `auto` (optional) is filler, such as finder results. Your videos stay spread evenly through the filler.
- `dur` is the length in seconds. The clock needs it to know what's on now.
- `epoch` is when the loop started. Everyone computes "now playing" from it, so the channel stays in sync without a server.
- `shuffle: true` mixes your items into a fixed shuffled order that's the same for every viewer.
- A YouTube item can be `{ "id": "…" }` or `{ "youtube": "…" }`. The owner must allow embedding; videos that refuse are skipped.
- HLS works natively in Safari. Other browsers load hls.js from jsDelivr only when an HLS item comes up.
- `credit`, `license`, `licenseUrl` and `link` show under the player. **Keep them for Creative Commons videos**, because the license requires attribution.

## 4. Options (attributes)

| Attribute | What it does |
|---|---|
| `src` | URL of the channel JSON |
| `name` | Name on the screen bug and loading slate |
| `logo` | Small round logo in the corner bug |
| `refresh` | Re-check the JSON every N seconds and switch lineups smoothly |
| `guide-rows` | How many "Up next" rows to show (default 8) |
| `no-guide` | Hide the guide |
| `no-now` | Hide the Now Playing block |

You can also set the channel from code: `player.channel = { items: [...] }`.

**Styling:** set CSS variables on the element: `--cp-accent`, `--cp-bg`, `--cp-card`, `--cp-line`, `--cp-ink`, `--cp-mute`, `--cp-radius`. Parts can be styled with `channel-player::part(screen | now | guide | bug | slate)`.

**Events:** `live` (playback started), `change` (`detail.item` is the new video), `skip` (a broken video was skipped), `error` (channel JSON failed to load).

## 5. The finder (optional, server side)

The finder runs anywhere with `fetch`: Cloudflare Workers, Node 18+, Deno or Bun. For storage, pass any object with `get(key)` and `put(key, string)`, such as a Cloudflare R2 bucket.

```js
import { configure, discover, loadAuto, saveAuto, publicAuto, maybeDiscover } from 'channel-player/finder';

configure({
  key: 'my-channel-finder.json',               // where it keeps its state
  userAgent: 'MyChannel/1.0 (+https://example.com)',
  topics: {
    gardening: {
      youtube: ['vegetable gardening', 'raised bed garden'],     // YouTube searches (needs YOUTUBE_API_KEY)
      archive: 'subject:(gardening OR horticulture)',            // Internet Archive search
      match: /\b(garden\w*|plants?|soil|seeds?|compost)\b/i      // a find must mention one of these
    }
  }
});

const env = { BUCKET: myR2Bucket, YOUTUBE_API_KEY: process.env.YOUTUBE_API_KEY };
await discover(env);                 // search now
await maybeDiscover(env);            // search only if the last run is over 6 hours old (call on page views; no cron needed)
const state = await loadAuto(env);   // { settings, items, pending, blocked, last }
const filler = publicAuto(state);    // put this in your channel JSON as "auto"
```

Approve finds by moving them from `state.pending` to `state.items`, then `saveAuto(env, state)`. To play finds without review, set `state.settings.auto = true`. Adding a key to `state.blocked` means that video is never found again.

**Rules the finder enforces:**
- Internet Archive: public domain, CC BY, CC BY-SA or CC BY-ND only. NonCommercial is never allowed.
- YouTube: embeddable, public, not age-restricted, playable in the US, safe-search strict. It plays through YouTube's own player, so views and ads stay with the creator.
- Every find must match your topic words, and it must not hit the blocklist (pranks, explicit content, conspiracy, extremism, hate and more). Override the blocklist with `configure({ block: /…/i })`.
- New finds **wait for approval** unless you turn auto on. Automatic search can't judge quality, so have a person review before anything airs on a brand's channel.

**YouTube key:** in Google Cloud, enable "YouTube Data API v3", create an API key and restrict it to that API. Store it as a secret; never put it in page code. Each search run uses about 400 of the free 10,000 daily units.

## 6. Plays with the iptv-kit headend

For a real live channel, the iptv-kit headend serves LL-HLS. Put its master playlist in a lineup as `{ "hls": "https://…/live/<channel>/master.m3u8", "live": true, "dur": 86400 }`.

## License

MIT
