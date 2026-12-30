// How much of each page's code never runs, measured on the finished visit.
// Prints compressed sizes: as sent now, and with unused functions stubbed out.
import zlib from 'node:zlib';
const br = s => zlib.brotliCompressSync(Buffer.from(s), { params: { [zlib.constants.BROTLI_PARAM_QUALITY]: 9, [zlib.constants.BROTLI_PARAM_LGWIN]: 22, [zlib.constants.BROTLI_PARAM_SIZE_HINT]: s.length } }).length;
export async function begin(cdp) { await cdp.send('Profiler.enable'); await cdp.send('Profiler.startPreciseCoverage', { callCount: true, detailed: false }); }
export async function end(cdp) {
  const { result } = await cdp.send('Profiler.takePreciseCoverage'); await cdp.send('Debugger.enable');
  const best = new Map();
  for (const s of result) { // the same file can be evaluated more than once: a function counts as used if any copy ran it
    if (!/^https?:/.test(s.url)) continue;
    const src = await cdp.send('Debugger.getScriptSource', { scriptId: s.scriptId }).then(r => r.scriptSource, () => ''); if (src.length < 3000) continue;
    const key = s.url + '|' + src.length, e = best.get(key) || { url: s.url, src, used: new Set(), dead: new Map() }; best.set(key, e);
    for (const f of s.functions) { const r = f.ranges[0], k = r.startOffset + '-' + r.endOffset; if (r.count > 0) e.used.add(k); else e.dead.set(k, [r.startOffset, r.endOffset]); }
  }
  const out = [];
  for (const e of best.values()) {
    const dead = [...e.dead].filter(([k]) => !e.used.has(k)).map(([, r]) => r).sort((a, b) => a[0] - b[0] || b[1] - a[1]);
    let at = 0, kept = '', n = 0, bytes = 0;
    for (const [a, b] of dead) {
      if (a < at) continue; const f = e.src.slice(a, b), body = f.indexOf('{'); if (b - a < 250 || body < 0 || body > 200) continue; // too small to be worth a placeholder
      kept += e.src.slice(at, a) + f.slice(0, body) + `{return $g(${n++},this,arguments)}`; at = b; bytes += b - a - body;
    }
    kept += e.src.slice(at);
    out.push({ url: e.url, plain: e.src.length, deadPlain: bytes, stubs: n, now: br(e.src), stubbed: br(kept) });
  }
  return out;
}
