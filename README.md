# Something Good KC — My Gifted Hands

> Ordering app for My Gifted Hands Catering: soul food pop-up pre-orders and catering with Stripe pay, a kitchen dashboard, a hand-blended oils shop with built-in formula safety checks, and Something Good TV, a 24/7 YouTube channel. Cloudflare Workers + D1 + R2. Live at somethinggoodkc.vip.

| Page | What |
|---|---|
| `/` | Food: pop-ups, Spicy Bowls, menu, catering, pay ahead |
| `/shop.html` | Oils: 10 signature perfume oils, custom hair-oil builder, hair & body care, bespoke consultation |
| `/tv.html` | Something Good TV: the client's YouTube videos in rotation, 24/7, same moment for every viewer |
| `/order.html` | Order status and alerts |
| `/kitchen.html` | Admin: orders, prep list, pop-ups, menu, customers, oils (batches, labels, formulas), TV lineup |

## Deploy (GitHub → Cloudflare, automatic)
Every push to `main` runs `.github/workflows/deploy.yml`, which updates the database tables and deploys the Worker.

1. **Cloudflare:** create the database and bucket once:
   `npx wrangler d1 create gifted-hands` (paste the `database_id` into `wrangler.toml`) and `npx wrangler r2 bucket create gifted-hands-files`.
2. **Domain:** add `somethinggoodkc.vip` to your Cloudflare account (register or transfer it, or point its nameservers to Cloudflare). `wrangler.toml` already routes the domain and `www` to the Worker.
3. **API token:** Cloudflare → My Profile → API Tokens → *Edit Cloudflare Workers* template, plus **D1: Edit** permission.
4. **GitHub secrets** (repo → Settings → Secrets and variables → Actions): `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ACCOUNT_ID`.
5. **App secrets** (one time, from a terminal): `npx wrangler secret put` each of `ADMIN_PASSWORD`, `STRIPE_SECRET`, `STRIPE_WEBHOOK_SECRET`, `TWILIO_SID`, `TWILIO_TOKEN`, `VAPID_PRIVATE_JWK`.
6. Push, or run the workflow by hand from the Actions tab.

## Oils shop: safety rules the app enforces
- **Ceilings:** every ingredient in `public/shop.json` has a max % in the finished product (`cap` for perfume oils, `hairCap` for hair oils). Starting values are conservative; replace them with the numbers on each supplier's IFRA certificate and SDS (Kitchen → Oils → Ingredient library). Formulas over a ceiling can't be saved or sold, and hair oils can't exceed 2% essential oil.
- **Flash point:** each blend shows its lowest-flash-point ingredient. Record each batch's tested or supplier-certified flash point; the batch then shows its USPS class (≤60 °C flammable: ground only, limited quantity).
- **Cure time:** perfume oils rest 14 days, hair oils 2 days; batches carry a "rests until" date.
- **Labels and records:** batch numbers, INCI ingredients in descending order, warnings and an adverse-event contact. Fill in the business address and contact on the label before printing.
- Not legal advice: confirm labeling, MoCRA and shipping requirements for your products.

## Every paid order reaches the kitchen
A paid order is confirmed three ways, whichever happens first: the Stripe webhook, the customer landing back on their order page (the app asks Stripe directly), or the kitchen screen, which checks recent unpaid checkouts with Stripe each time it refreshes (at most every 30 seconds). The status flip is atomic, so the chef gets one alert (text, email and push), never duplicates.

## Something Good TV
**Curated programming** (no API key needed) lives in `CURATED` at the bottom of `worker/tvfind.js`: Kansas City hip hop (Rich The Factor, Fat Tone, Strange Music's KC artists), soul-food cooking (Smokin' & Grillin' with AB, Soul Food Cooking) and licensed free movies (Popcornflix, FilmRise Movies). Hand-picked videos always play; channel and playlist feeds refresh every 6 hours with their newest uploads (no Shorts or trailers). Add an artist or channel by adding a video ID, `channel` ID or `playlist` ID there. Videos that block embedding are skipped automatically.

Kitchen → TV: paste YouTube links, reorder, save. The channel loops the list around the clock, and every viewer sees the same video at the same moment. Videos must allow embedding.

---

# My Gifted Hands Catering — pop-up ordering PWA

Advance ordering and payment for pop-up sales and catering, with no storefront needed.

| Page | Who | What |
|---|---|---|
| `/` | Customers | Upcoming pop-ups, live menu, cart, choose pickup time or catering date, pay with Stripe |
| `/order.html?id=…` | Customers | Live order status, turn on push alerts, "My orders" list on this phone |
| `/kitchen.html` | Chef (admin key) | Orders board + Ready alerts, prep list per pop-up, pop-up scheduler, menu editor + photos, customer database + CSV |

**Stack:** one Cloudflare Worker serves the app and the API.
- **D1** database: `customers`, `orders`, `popups`, `notices` (`worker/schema.sql`)
- **R2** bucket `gifted-hands-files`:
  - `menu.json`: the live menu
  - `menu-history/`: a backup on every save
  - `menu/<item>.jpg`: photos
  - `receipts/YYYY-MM/<order>.json`
  - `exports/customers-*.csv`
- **Stripe Checkout** for payment, **Twilio** for texts, **Web Push** (VAPID) for phone alerts

## How a pop-up works
1. In the Kitchen → **Pop-ups**, enter the venue, date, and the time ordering closes. Build the pickup times (for example 11:00–2:00 every 30 min, 12 orders each). Optionally limit the menu or cap items (e.g. "Oxtails: 30").
2. Customers pick the pop-up and a pickup time, then pay. The Worker checks the prices, cutoff, slot capacity and sold-out caps on the server. An unpaid checkout holds its spot for 31 minutes, then releases it.
3. Stripe webhook → order becomes **paid**, chef gets a text, customer gets a confirmation text if they opted in, and a receipt is saved to R2.
4. Pop-up day: Kitchen → **Orders**, filter to the pop-up, and the **prep list** shows totals per item. Then work each order: **Start cooking → Ready — alert customer → Picked up**. Ready sends the text and the push alert.

## Setup (about 30 minutes)
```bash
npm install
npx wrangler login
npx wrangler d1 create gifted-hands          # paste database_id into wrangler.toml
npx wrangler r2 bucket create gifted-hands-files
npm run db:init                              # create tables
npm run vapid                                # push keys: public → wrangler.toml, private → secret below
npx wrangler secret put ADMIN_PASSWORD       # kitchen sign-in at https://somethinggoodkc.vip/admin
npx wrangler secret put STRIPE_SECRET        # sk_live_… (start with sk_test_…)
npx wrangler secret put STRIPE_WEBHOOK_SECRET
npx wrangler secret put TWILIO_SID
npx wrangler secret put TWILIO_TOKEN
npx wrangler secret put VAPID_PRIVATE_JWK
npm run deploy
```
Then:
- **Stripe** → Developers → Webhooks → add `https://<your-domain>/api/stripe-webhook`, event `checkout.session.completed`. Copy the signing secret into `STRIPE_WEBHOOK_SECRET`.
- **wrangler.toml [vars]:** set `TWILIO_FROM`, `OWNER_PHONE` (chef's cell), and `VAPID_SUBJECT` (business email).
- **Custom domain:** Workers → gifted-hands → Settings → Domains.
- **Menu:** the first save from the Kitchen copies `public/menu.json` (sample items and prices) into R2. Edit the real menu there.

Local dev: create `.dev.vars` with `ADMIN_TOKEN=…`, run `npm run db:init:local`, then `npm run dev`.

## Things to know
- **Texting in the US** needs Twilio A2P 10DLC registration (brand + campaign) before carriers deliver texts. Allow 1–3 weeks. Checkout has the opt-in wording and every text says "Reply STOP".
- **iPhone push** only works after the customer adds the app to their Home Screen (iOS 16.4+). Android and desktop work in the browser. Texts cover everyone else.
- **Refunds and cancellations:** cancelling in the Kitchen frees the spot. Issue the refund in the Stripe dashboard.
- **Updating the app:** bump `VERSION` in `public/sw.js` whenever files in `public/` change. Menu edits don't need this.
- **Sales tax:** prices are charged as listed. Turn on Stripe Tax, or build tax into prices, per Missouri/KC rules for prepared food.

## Admin security
- Admin lives at **/admin** (old /kitchen.html redirects there). Sign in with `ADMIN_PASSWORD`.
- Set or change it: Cloudflare → Workers & Pages → gifted-hands → Settings → Variables and Secrets → Add → Secret.
  The **Setup** tab inside the admin has a password generator, direct links and the full instructions.
- Sessions: signed HttpOnly `__Host-` cookie, Secure, SameSite=Strict, 12 h. Changing the password signs everyone out.
- 8 wrong passwords from one IP → locked 15 minutes. Every sign-in is logged (Setup → Recent sign-ins).
- Writes require same-origin requests (CSRF guard). Admin responses are `no-store`, `noindex`, and can't be framed.
- `ADMIN_TOKEN` is optional, only for scripts (`Authorization: Bearer …`).
- Local dev: put `ADMIN_PASSWORD=…` in `.dev.vars` (git-ignored).
