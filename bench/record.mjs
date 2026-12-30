import { phone, visit, sites } from './browser.mjs';
import { spawn } from 'node:child_process'; import fs from 'node:fs';
const [name, port] = process.argv.slice(2);
const dir = new URL('./corpus/' + name, import.meta.url).pathname;
fs.rmSync(dir, { recursive: true, force: true }); fs.mkdirSync(dir, { recursive: true });
const rec = spawn(new URL('./out/replay', import.meta.url).pathname, ['record', '-dir', dir, '-listen', '127.0.0.1:' + port], { stdio: 'inherit' });
await new Promise(r => setTimeout(r, 500));
const p = await phone('http://127.0.0.1:' + port);
try {
  const r = await visit(p.page, sites[name], { settle: 4000, step: 700 });
  const title = await p.page.title().catch(() => '');
  await p.page.screenshot({ path: dir + '/shot.png' }).catch(() => {});
  const L = fs.readFileSync(dir + '/index.jsonl', 'utf8').trim().split('\n').map(JSON.parse);
  const by = {}; for (const e of L) { const t = (e.header['Content-Type']?.[0] || '?').split(';')[0]; by[t] = (by[t] || 0) + e.size; }
  const top = Object.entries(by).sort((a, b) => b[1] - a[1]).slice(0, 6).map(([k, v]) => `${k}=${(v / 1e6).toFixed(2)}`).join(' ');
  console.log(name, r.status, r.screens + 'scr', L.length + 'req', (L.reduce((a, e) => a + e.size, 0) / 1e6).toFixed(1) + 'MB', '|', title.slice(0, 50), '|', top);
} finally { await p.close(); rec.kill(); }
