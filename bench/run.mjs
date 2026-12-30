// node run.mjs --sites nytimes,cnn --modes direct,arachnidium,gossamer --runs 1 --jobs 2 --ref ../../Arachnidium
import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs'; import path from 'node:path'; import { parseArgs } from 'node:util';
import { phone, visit, quietly, sites, sleep } from './browser.mjs'; import * as coverage from './coverage.mjs';
const { values: o } = parseArgs({ options: {
  sites: { type: 'string', default: Object.keys(sites).join() }, modes: { type: 'string', default: 'direct,arachnidium,gossamer' }, runs: { type: 'string', default: '1' }, jobs: { type: 'string', default: '1' },
  mbit: { type: 'string', default: '10' }, rtt: { type: 'string', default: '60ms' }, ref: { type: 'string', default: process.env.ARACHNIDIUM || '' }, out: { type: 'string', default: 'out/results.json' },
  cpus: { type: 'string', default: '4' }, repeat: { type: 'boolean', default: false }, config: { type: 'string', default: '{}' }, shots: { type: 'boolean', default: false } } });
const here = path.dirname(new URL(import.meta.url).pathname), root = path.dirname(here);
const docker = (...a) => execFileSync('docker', a, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
const live = new Set(); let ports = 20000 + process.pid % 3000 * 4;
const cleanup = () => { for (const c of live) try { docker('rm', '-f', c); } catch {} live.clear(); try { execFileSync('pkill', ['-f', 'user-data-dir=.*/gsm-chrome-' + process.pid + '-']); } catch {} };
process.on('exit', cleanup); for (const s of ['SIGINT', 'SIGTERM']) process.on(s, () => process.exit(1));
try { docker('network', 'inspect', 'gsm-bench'); } catch { docker('network', 'create', '--internal', '--subnet', '172.31.99.0/24', 'gsm-bench'); }
const ipOf = n => docker('inspect', '-f', '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}', n);

async function start(site, mode, id) {
  const org = `gsm-org-${id}`, prx = `gsm-prx-${id}`, T = `/tmp/gsm-${id}`;
  live.add(org); live.add(prx);
  docker('run', '-d', '--rm', '--name', org, '--network', 'gsm-bench', '-v', `${here}:/bench:ro`, '-v', '/usr:/usr:ro', 'gossamer-bench', 'sh', '-c',
    `IP=$(hostname -i); echo nameserver $IP > /etc/resolv.conf; /bench/out/replay tunnel -listen $IP:8080 & exec /bench/out/replay serve -dir /bench/corpus/${site} -extra /bench/extra -ip $IP -rtt 20ms`);
  const ip = ipOf(org);
  const box = ['run', '-d', '--name', prx, '--network', 'gsm-bench', '--cpus', o.cpus, '--memory', '3g', '-e', 'SSL_CERT_FILE=/bench/corpus/ca.pem', '-e', 'REQUESTS_CA_BUNDLE=/bench/corpus/ca.pem', '-v', `${here}:/bench:ro`, '-v', '/usr:/usr:ro', '-v', '/etc/ssl:/etc/ssl:ro'];
  const dns = `echo nameserver ${ip} > /etc/resolv.conf`;
  if (mode === 'direct') return { org, ca: here + '/corpus/ca.pem', target: ip + ':8080', stop() { cleanupOne(org); } };
  if (mode === 'arachnidium') docker(...box, '-v', `${o.ref}:/src:ro`, ...(process.env.UV_PYTHON_INSTALL_DIR ? ['-v', `${process.env.UV_PYTHON_INSTALL_DIR}:${process.env.UV_PYTHON_INSTALL_DIR}:ro`] : []), 'gossamer-bench', 'sh', '-c',
    // His code, unmodified: only the listener differs, a plain proxy port instead of WireGuard.
    `${dns}; cp -r /src /app; cd /app; sed -i 's/"ENABLE_GUI": true/"ENABLE_GUI": false/' defaults.json; echo '{"server_key":"kO3Zm0v1bEr0yVvBzJcSgOqk7gq2m2n2oUuGm7wq2Gk=","client_key":"kO3Zm0v1bEr0yVvBzJcSgOqk7gq2m2n2oUuGm7wq2Gk="}' > wg-keys.json; exec /src/.venv/bin/python -c "from mitmproxy.tools.main import mitmdump; mitmdump(args=['-s','addon.py','--mode','regular@8080','--listen-host','0.0.0.0','--set','http3=false','--set','block_global=false','--set','ssl_verify_upstream_trusted_ca=/bench/corpus/ca.pem','-q'])"`);
  else if (mode === 'compy') docker(...box, '-v', `${process.env.COMPY}:/compy:ro`, 'gossamer-bench', 'sh', '-c', // built from source, default settings
    `${dns}; mkdir /d; cd /d; openssl req -x509 -newkey rsa:2048 -nodes -keyout ca.key -out ca.pem -days 9 -subj /CN=compy; exec /compy -host :8080 -ca ca.pem -cakey ca.key`);
  else {
    const cfg = { listen: ':8080', wireguard: '', dashboard: '', upstream_ca: '/bench/corpus/ca.pem', ...JSON.parse(o.config) };
    docker(...box, '-v', `${root}/gossamer:/gossamer:ro`, '-e', `CFG=${JSON.stringify(cfg)}`, '-e', `GOSSAMER_LOG=${process.env.REQLOG || ''}`, '-e', `GOSSAMER_CPUPROFILE=${process.env.PROFILE ? '/d/cpu.prof' : ''}`, 'gossamer-bench', 'sh', '-c', `${dns}; mkdir /d; echo "$CFG" > /d/config.json; exec /gossamer -data /d`);
  }
  const pip = ipOf(prx);
  for (let i = 0; ; i++) {
    try { execFileSync('curl', ['-s', '-o', '/dev/null', '-m', '4', '-x', `http://${pip}:8080`, 'http://api.ipify.org/'], { stdio: 'ignore' }); break; }
    catch { if (i > 60) throw new Error(mode + ' did not start: ' + docker('logs', '--tail', '20', prx)); await sleep(300); }
  }
  await sleep(2500); // blocklist, helpers
  const ca = `/tmp/gsm-ca-${id}.pem`;
  fs.writeFileSync(ca, docker('exec', prx, 'cat', mode === 'arachnidium' ? '/root/.mitmproxy/mitmproxy-ca-cert.pem' : '/d/ca.pem'));
  return { org, prx, ca, target: pip + ':8080', stop() { cleanupOne(prx); cleanupOne(org); fs.rmSync(ca, { force: true }); } };
}
const cleanupOne = c => { if (process.env.LOGS) try { console.error(c, execFileSync('sh', ['-c', `docker logs --tail 15 ${c} 2>&1`], { encoding: 'utf8' })); } catch {} try { docker('rm', '-f', c); } catch {} live.delete(c); };
const usage = c => { if (!c) return { cpu: 0, mem: 0 }; const [a, m, st] = docker('exec', c, 'sh', '-c', 'grep usage_usec /sys/fs/cgroup/cpu.stat; cat /sys/fs/cgroup/memory.peak; cut -d")" -f2 /proc/1/stat').split('\n'); return { cpu: +a.split(' ')[1] / 1e6, mem: +m / 1048576, self: (+st.split(' ')[12] + +st.split(' ')[13]) / 100, kids: (+st.split(' ')[14] + +st.split(' ')[15]) / 100 }; };

async function measure(site, mode, run, s) {
  const port = ports; ports += 2;
  const link = spawn(here + '/out/link', ['-listen', `127.0.0.1:${port}`, '-to', s.target, '-mbit', o.mbit, '-rtt', o.rtt, '-control', `127.0.0.1:${port + 1}`], { stdio: 'inherit' });
  const count = p => fetch(`http://127.0.0.1:${port + 1}/${p}`).then(r => r.json());
  const out = [];
  try {
    await sleep(200);
    const u0 = usage(s.prx); let shared;
    for (let k = 0; k < (o.repeat ? 2 : 1); k++) {
      const p = shared || await phone(`http://127.0.0.1:${port}`, s.ca);
      try {
        await p.page.goto('about:blank'); await sleep(300); await count('reset');
        await p.page.evaluateOnNewDocument(() => { window.__lcp = 0; new PerformanceObserver(l => { for (const e of l.getEntries()) window.__lcp = e.startTime; }).observe({ type: 'largest-contentful-paint', buffered: true }); });
        p.cdp.removeAllListeners('Network.responseReceived'); p.cdp.removeAllListeners('Network.loadingFinished'); const bodies = {}; await p.cdp.send('Network.enable'); const typ = {}, reqs = {};
        p.cdp.on('Network.responseReceived', e => { reqs[e.requestId] = e; });
        p.cdp.on('Network.loadingFinished', e => { const r = reqs[e.requestId]; if (r) { typ[r.type] = (typ[r.type] || 0) + e.encodedDataLength; bodies[r.response.url] = e.encodedDataLength; } });
        const errors = []; p.page.removeAllListeners('pageerror'); p.page.on('pageerror', e => errors.push(String(e?.message || e).slice(0, 160)));
        const failed = []; p.page.removeAllListeners('requestfailed'); p.page.on('requestfailed', q => failed.push(`${q.failure()?.errorText} ${q.method()} ${q.resourceType()} ${q.url().slice(0, 140)}`));
        if (process.env.COVERAGE) await coverage.begin(p.cdp);
        const t0 = Date.now(); const v = await visit(p.page, sites[site]); if (typeof v.status !== 'number') throw new Error('page failed: ' + v.status);
        const m = await quietly(p.page, () => ({ lcp: window.__lcp, fcp: performance.getEntriesByName('first-contentful-paint')[0]?.startTime, ttfb: performance.getEntriesByType('navigation')[0]?.responseStart, height: document.documentElement.scrollHeight,
          imgs: [...document.images].map(i => { const r = i.getBoundingClientRect(); return [i.currentSrc, Math.round(r.width), Math.round(r.height), i.naturalWidth, i.complete, Math.round(r.left), Math.round(r.top + scrollY), i.checkVisibility({ opacityProperty: true, visibilityProperty: true })]; }) })).catch(() => ({}));
        const c = await count('get');
        if (o.shots) await p.page.screenshot({ path: `${here}/out/${site}-${mode}.png` });
        out.push({ site, mode, run, visit: k + 1, ...v, ...m, wall: Date.now() - t0, down: c.down, up: c.up, conns: c.conns, types: typ, bodies, errors, failed, code: process.env.COVERAGE ? await coverage.end(p.cdp) : undefined });
        if (o.repeat && k === 0) { shared = p; p.keep = true; }
      } finally { if (!p.keep) await p.close(); p.keep = false; }
    }
    const u1 = usage(s.prx); out[0].cpu = u1.cpu - u0.cpu; out[0].mem = u1.mem; out[0].self = u1.self; out[0].kids = u1.kids;
    if (process.env.PROFILE && s.prx && mode === 'gossamer') { docker('stop', s.prx); docker('cp', `${s.prx}:/d/cpu.prof`, `${here}/out/cpu-${site}.prof`); }
    if (process.env.REQLOG && s.prx && mode === 'gossamer') fs.writeFileSync(`${here}/out/req-${site}.log`, execFileSync('sh', ['-c', `docker logs ${s.prx} 2>&1`], { maxBuffer: 1 << 28 }));
  } finally { link.kill(); }
  return out;
}
const queue = []; for (let r = 0; r < +o.runs; r++) for (const s of o.sites.split(',')) for (const m of o.modes.split(',')) queue.push([s, m, r]);
const results = [];
// Whole batches start and stop together: Chrome aborts requests whenever a
// network interface appears, and every container start creates one.
for (let i = 0; i < queue.length; i += +o.jobs) {
  const batch = queue.slice(i, i + +o.jobs);
  const up = await Promise.all(batch.map(q => start(q[0], q[1], `${process.pid}-${q.join('-')}`).catch(e => (console.log(q.join(' '), 'START FAILED', String(e).slice(0, 400)), null))));
  await sleep(500);
  await Promise.all(batch.map(async (q, k) => {
    if (!up[k]) return;
    try {
      const rs = await measure(...q, up[k]); results.push(...rs);
      for (const r of rs) console.log(`${r.site.padEnd(10)} ${r.mode.padEnd(12)} v${r.visit} ${(r.down / 1e6).toFixed(2).padStart(6)}MB up ${(r.up / 1e3).toFixed(0).padStart(4)}K load ${r.load} fcp ${Math.round(r.fcp)} lcp ${Math.round(r.lcp)} scr ${r.screens} err ${r.errors.length} cpu ${(r.cpu || 0).toFixed(1)}s (self ${r.self ?? 0} ffmpeg ${r.kids ?? 0}) mem ${(r.mem || 0).toFixed(0)}M | ` + Object.entries(r.types).sort((a, b) => b[1] - a[1]).slice(0, 6).map(([k, v]) => `${k} ${(v / 1e3).toFixed(0)}K`).join(' '));
    } catch (e) { console.log(q.join(' '), 'FAILED', String(e).slice(0, 600)); }
  }));
  up.forEach(s => s?.stop());
  fs.writeFileSync(path.resolve(here, o.out), JSON.stringify(results));
}
process.exit(0);
