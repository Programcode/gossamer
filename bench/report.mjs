// node report.mjs out/a.json [out/b.json ...]   medians per site and mode
import fs from 'node:fs';
const R = process.argv.slice(2).flatMap(f => JSON.parse(fs.readFileSync(f)));
const med = a => { a = a.filter(x => x >= 0).sort((x, y) => x - y); return a.length ? (a[(a.length - 1) >> 1] + a[a.length >> 1]) / 2 : NaN; };
const modes = ['direct', 'arachnidium', 'compy', 'gossamer'].filter(m => R.some(r => r.mode === m)), siteList = [...new Set(R.map(r => r.site))].sort();
const seen = i => i[1] > 1 && i[2] > 1, key = i => i[0].split('?')[0];
const shown = r => new Set(r.imgs.filter(i => seen(i) && i[3] > 0).map(key)).size;
const base = r => R.find(d => d.mode === 'direct' && d.site === r.site && d.visit === r.visit);
const moved = r => { const d = base(r); if (!d) return NaN; const G = new Map(r.imgs.filter(seen).map(i => [key(i), i])); return d.imgs.filter(i => seen(i) && i[3] > 0 && G.has(key(i)) && (Math.abs(G.get(key(i))[1] - i[1]) > 3 || Math.abs(G.get(key(i))[2] - i[2]) > 3)).length; };
const cols = [['MB, first visit', r => r.down / 1e6, 2, 1], ['MB, repeat visit', r => r.down / 1e6, 2, 2], ['first paint ms', r => r.fcp, 0, 1], ['first paint ms, repeat', r => r.fcp, 0, 2], ['load event ms', r => r.load, 0, 1],
  ['proxy CPU s', r => r.cpu ?? NaN, 1, 1], ['proxy peak MB', r => r.mem ?? NaN, 0, 1], ['images shown', shown, 0, 1], ['image boxes with a different size', moved, 0, 1], ['script errors', r => r.errors?.length ?? NaN, 0, 1]];
for (const [n, f, d, v] of cols) {
  const T = siteList.map(s => [s, modes.map(m => med(R.filter(r => r.site === s && r.mode === m && r.visit === v).map(f)))]);
  if (!T.length) continue;
  const full = T.filter(([, x]) => x.every((y, i) => !isNaN(y) || (modes[i] === 'direct' && n.startsWith('proxy'))));
  console.log('\n' + n + '\n' + ''.padEnd(11) + modes.map(m => m.padStart(12)).join(''));
  for (const [s, x] of T) console.log(s.padEnd(11) + x.map(y => (isNaN(y) ? '-' : y.toFixed(d)).padStart(12)).join(''));
  console.log(`sum of ${full.length}`.padEnd(11) + modes.map((_, i) => full.reduce((a, [, x]) => a + (x[i] || 0), 0).toFixed(d).padStart(12)).join(''));
}
