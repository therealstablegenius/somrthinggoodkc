// Generates the VAPID key pair for web push.
// Usage: node scripts/gen-vapid.mjs
const { subtle } = globalThis.crypto;
const kp = await subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify']);
const jwk = await subtle.exportKey('jwk', kp.privateKey);
const raw = new Uint8Array(await subtle.exportKey('raw', kp.publicKey));
const b64u = b => Buffer.from(b).toString('base64').replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
console.log('VAPID_PUBLIC (put in wrangler.toml [vars]):\n' + b64u(raw) + '\n');
console.log('VAPID_PRIVATE_JWK (run: npx wrangler secret put VAPID_PRIVATE_JWK, then paste):\n' + JSON.stringify(jwk));
