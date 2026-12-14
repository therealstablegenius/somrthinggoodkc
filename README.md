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
npx wrangler secret put ADMIN_TOKEN          # long random string = kitchen login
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
