-- My Gifted Hands Catering — D1 schema
-- Pop-up sales: each pop-up is a date + place with pickup windows
CREATE TABLE IF NOT EXISTS popups (
  id        TEXT PRIMARY KEY,
  title     TEXT NOT NULL,              -- e.g. 'Sunday Soul Food Pop-Up'
  place     TEXT NOT NULL,              -- venue name
  address   TEXT,
  date      TEXT NOT NULL,              -- YYYY-MM-DD
  cutoff    TEXT NOT NULL,              -- ISO datetime; ordering closes
  slots     TEXT NOT NULL,              -- JSON [{t:'11:00',cap:15}]
  items     TEXT,                       -- JSON [itemId] or null = full menu
  limits    TEXT,                       -- JSON {itemId: maxQty} sell-out caps
  note      TEXT,
  status    TEXT NOT NULL DEFAULT 'open', -- open|closed|draft
  created   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS popups_date ON popups(date);

CREATE TABLE IF NOT EXISTS customers (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  phone        TEXT NOT NULL UNIQUE,      -- E.164, e.g. +18165551234
  email        TEXT,
  sms_ok       INTEGER NOT NULL DEFAULT 0, -- customer opted in to order texts
  notes        TEXT,                       -- chef's private notes (allergies, regulars)
  order_count  INTEGER NOT NULL DEFAULT 0,
  total_cents  INTEGER NOT NULL DEFAULT 0,
  created      TEXT NOT NULL,
  last_order   TEXT
);

CREATE TABLE IF NOT EXISTS orders (
  id             TEXT PRIMARY KEY,
  customer_id    TEXT NOT NULL REFERENCES customers(id),
  kind           TEXT NOT NULL DEFAULT 'popup', -- popup|catering
  popup_id       TEXT REFERENCES popups(id),
  slot           TEXT,                     -- pickup window start, e.g. '11:30'
  items          TEXT NOT NULL,            -- JSON [{id,name,size,qty,cents}]
  total_cents    INTEGER NOT NULL,
  status         TEXT NOT NULL,            -- pending|paid|preparing|ready|done|cancelled
  how            TEXT,                     -- Pickup|Delivery
  event_date     TEXT,
  event_time     TEXT,
  guests         INTEGER,
  address        TEXT,
  notes          TEXT,
  push           TEXT,                     -- JSON web push subscription
  stripe_session TEXT,
  created        TEXT NOT NULL,
  updated        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS orders_status ON orders(status, created);
CREATE INDEX IF NOT EXISTS orders_customer ON orders(customer_id, created);

-- Last notification per push endpoint (payload-free pushes read it from here)
CREATE TABLE IF NOT EXISTS notices (
  endpoint TEXT PRIMARY KEY,
  title    TEXT NOT NULL,
  body     TEXT NOT NULL,
  url      TEXT NOT NULL,
  created  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS orders_popup ON orders(popup_id, slot);

-- Oils shop: every blend made is a batch (traceability for labels and safety records)
CREATE TABLE IF NOT EXISTS batches (
  id        TEXT PRIMARY KEY,           -- batch number printed on the label, e.g. GH-GOLDEN-261214-1
  product   TEXT NOT NULL,              -- signature id, or 'hair'
  name      TEXT NOT NULL,
  kind      TEXT NOT NULL,              -- perfume|hair
  formula   TEXT NOT NULL,              -- JSON [{id,pct}] as made
  units     INTEGER NOT NULL,
  made      TEXT NOT NULL,              -- YYYY-MM-DD
  ready     TEXT NOT NULL,              -- made + cure days
  fp        REAL,                       -- measured or supplier-certified flash point of the finished blend, °C
  ifra_ref  TEXT,                       -- IFRA certificate / supplier references
  lots      TEXT,                       -- supplier lot numbers
  order_id  TEXT,                       -- for made-to-order blends
  notes     TEXT,
  status    TEXT NOT NULL DEFAULT 'curing', -- curing|ready|sold|recalled
  created   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS batches_product ON batches(product, made);

CREATE TABLE IF NOT EXISTS admin_logins (
  ip TEXT NOT NULL,
  at INTEGER NOT NULL,
  ok INTEGER NOT NULL,
  agent TEXT
);
CREATE INDEX IF NOT EXISTS admin_logins_ip_at ON admin_logins (ip, at);

CREATE TABLE IF NOT EXISTS admin_push (
  endpoint TEXT PRIMARY KEY,
  sub TEXT NOT NULL,
  created TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS app_keys (k TEXT PRIMARY KEY, v TEXT NOT NULL);
