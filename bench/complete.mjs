// Fills gaps a single recording leaves: whole files for media fetched in ranges,
// and every HLS rendition, so a proxy is free to choose a different one.
import fs from 'node:fs'; import crypto from 'node:crypto';
import { sites } from './browser.mjs';
const UA = 'Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Mobile Safari/537.36';
const pool = async (xs, n, f) => { const q = [...xs]; await Promise.all(Array.from({ length: n }, async () => { while (q.length) await f(q.shift()); })); };
for (const s of process.argv.slice(2).length ? process.argv.slice(2) : Object.keys(sites)) {
  const dir = new URL('./corpus/' + s, import.meta.url).pathname, idx = dir + '/index.jsonl';
  const L = fs.readFileSync(idx, 'utf8').trim().split('\n').map(JSON.parse), have = new Set(L.filter(e => e.status === 200).map(e => e.url));
  let added = 0, bytes = 0;
  const get = async u => {
    if (have.has(u)) return fs.readFileSync(`${dir}/body/${L.find(e => e.url === u && e.status === 200).body}`);
    have.add(u);
    const r = await fetch(u, { headers: { 'user-agent': UA, 'accept-encoding': 'identity', referer: sites[s] }, signal: AbortSignal.timeout(40000) }).catch(() => null);
    if (!r?.ok) return null;
    const b = Buffer.from(await r.arrayBuffer()); if (b.length > 60e6) return null;
    const name = crypto.createHash('sha256').update(b).digest('hex').slice(0, 24); fs.writeFileSync(`${dir}/body/${name}`, b);
    const header = {}; for (const [k, v] of r.headers) if (!/^(content-(encoding|length)|set-cookie|transfer-encoding|connection|alt-svc)$/.test(k)) header[k.replace(/(^|-)./g, c => c.toUpperCase())] = [v];
    const e = { method: 'GET', url: u, status: 200, header, body: name, size: b.length }; L.push(e); fs.appendFileSync(idx, JSON.stringify(e) + '\n'); added++; bytes += b.length; return b;
  };
  await pool(new Set(L.filter(e => e.status === 206 && e.method === 'GET').map(e => e.url)), 6, get);
  for (const m of L.filter(e => /mpegurl/i.test(e.header['Content-Type']?.[0] || '') || /\.m3u8/.test(e.url))) {
    const t = fs.readFileSync(`${dir}/body/${m.body}`, 'latin1'); if (!t.includes('#EXT-X-STREAM-INF')) continue;
    const vars = [...t.split('\n').filter(l => l && l[0] !== '#'), ...[...t.matchAll(/#EXT-X-MEDIA:.*URI="([^"]+)"/g)].map(x => x[1])].map(v => new URL(v.trim(), m.url).href);
    await pool(vars, 4, async v => {
      const p = await get(v); if (!p) return; const pt = p.toString('latin1');
      const segs = [...[...pt.matchAll(/#EXT-X-MAP:.*URI="([^"]+)"/g)].map(x => x[1]), ...pt.split('\n').filter(l => l && l[0] !== '#').slice(0, 10)].map(x => new URL(x.trim(), v).href);
      await pool(segs, 4, get);
    });
  }
  console.log(s, 'added', added, (bytes / 1e6).toFixed(1) + 'MB');
}
