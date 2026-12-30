// node live.mjs   Real sites through a real Gossamer, no recordings.
import { spawn } from 'node:child_process'; import fs from 'node:fs'; import os from 'node:os'; import path from 'node:path';
import { phone, sleep } from './browser.mjs';
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'gsm-live-')), port = 21000 + process.pid % 5000;
fs.writeFileSync(dir + '/config.json', JSON.stringify({ listen: `127.0.0.1:${port}`, wireguard: '', dashboard: '' }));
const g = spawn(new URL('../gossamer', import.meta.url).pathname, ['-data', dir], { stdio: 'inherit' });
const p = await (async () => { await sleep(6000); return phone(`http://127.0.0.1:${port}`, dir + '/ca.pem'); })();
let failed = 0;
const check = async (name, url, fn) => {
  try { await p.page.goto(url, { waitUntil: 'load', timeout: 30000 }); await sleep(1500); const r = await fn(p.page); console.log(r ? 'ok  ' : 'FAIL', name, typeof r === 'string' ? r : ''); if (!r) failed++; }
  catch (e) { failed++; console.log('FAIL', name, String(e).slice(0, 160)); }
};
try {
  await check('reCAPTCHA v2 checkbox appears', 'https://www.google.com/recaptcha/api2/demo', async pg => { await sleep(3000); return pg.frames().some(f => f.url().includes('/recaptcha/api2/anchor')) && pg.evaluate(() => typeof grecaptcha.getResponse() === 'string' && 'widget ready'); });
  await check('reCAPTCHA v3 token', 'https://recaptcha-demo.appspot.com/recaptcha-v3-request-scores.php', pg => pg.evaluate(async () => { const key = [...document.scripts].map(s => s.src.match(/render=([\w-]{30,})/)?.[1]).find(Boolean); const t = await Promise.race([grecaptcha.execute(key, { action: 'homepage' }), new Promise(r => setTimeout(r, 12000))]); return t && t.length > 100 && `token of ${t.length} characters`; }));
  await check('two reCAPTCHA widgets', 'https://example.com/', pg => pg.evaluate(() => new Promise(r => { // Google's public test key
    window.two = () => { for (const i of [1, 2]) { const d = document.createElement('div'); document.body.append(d); try { grecaptcha.render(d, { sitekey: '6LeIxAcTAAAAAJcZVRqyHh71UMIEGNQ_MXjiZKhI' }); } catch (e) { r(''); } } setTimeout(() => r(document.querySelectorAll('iframe[src*=anchor]').length === 2 && grecaptcha.getResponse(1) === ''), 6000); };
    const s = document.createElement('script'); s.src = 'https://www.google.com/recaptcha/api.js?onload=two&render=explicit'; document.head.append(s); })));
  await check('WebSocket echo', 'https://example.com/', pg => pg.evaluate(() => new Promise(r => { const w = new WebSocket('wss://ws.postman-echo.com/raw'); w.onopen = () => w.send('hi'); w.onmessage = e => r(e.data === 'hi'); w.onerror = () => r(false); setTimeout(() => r(false), 9000); })));
  await check('Wikipedia article and images', 'https://en.wikipedia.org/wiki/Spider_web', pg => pg.evaluate(() => { const i = [...document.images].filter(i => i.complete && i.naturalWidth); return document.querySelector('h1')?.innerText === 'Spider web' && i.length > 2 && `${i.length} images`; }));
  await check('Wikipedia search as you type', 'https://en.m.wikipedia.org/w/index.php?search=orb+weaver', pg => pg.evaluate(() => /weaver/i.test(document.body.innerText)));
  await check('GitHub code page', 'https://github.com/mitmproxy/mitmproxy/blob/main/README.md', pg => pg.evaluate(() => /mitmproxy/.test(document.body.innerText) && document.title));
  await check('Google Fonts', 'https://fonts.google.com/specimen/Inter', pg => pg.evaluate(async () => { await document.fonts.ready; return [...document.fonts].filter(f => f.status === 'loaded').length + ' fonts loaded'; }));
  await check('MDN', 'https://developer.mozilla.org/en-US/docs/Web/HTTP', pg => pg.evaluate(() => document.querySelector('h1')?.innerText));
  await check('Hacker News', 'https://news.ycombinator.com/', pg => pg.evaluate(() => document.querySelectorAll('.athing').length >= 30));
  await check('Cyrillic page keeps its letters', 'https://ru.wikipedia.org/wiki/Паутина', pg => pg.evaluate(() => /Паутина/.test(document.querySelector('h1')?.innerText)));
  await check('YouTube plays', 'https://m.youtube.com/watch?v=jNQXAC9IVRw', async pg => { await sleep(5000); return pg.evaluate(() => { const v = document.querySelector('video'); if (/not a bot/.test(document.body.innerText)) return 'untested: YouTube wants a sign-in from this address, proxy or not'; return v && (v.readyState >= 2 || v.currentTime > 0) ? `at ${v.currentTime.toFixed(1)}s` : ''; }); });
  await check('HLS test stream', 'https://hlsjs.video-dev.org/demo/?src=https%3A%2F%2Ftest-streams.mux.dev%2Fx36xhzz%2Fx36xhzz.m3u8', async pg => { await sleep(7000); return pg.evaluate(() => { const v = document.querySelector('video'); return v && v.videoHeight > 0 && v.videoHeight <= 480 && `${v.videoWidth}x${v.videoHeight} at ${v.currentTime.toFixed(1)}s`; }); });
  await p.page.screenshot({ path: new URL('./out/live.png', import.meta.url).pathname });
} finally { await p.close(); g.kill(); await sleep(300); const s = JSON.parse(fs.readFileSync(dir + '/stats.json')); let b = 0, a = 0; for (const c of Object.values(s.categories)) { b += c.before; a += c.after; } console.log(`${(b / 1e6).toFixed(1)} MB -> ${(a / 1e6).toFixed(1)} MB, ${s.blocked} blocked`); fs.rmSync(dir, { recursive: true, force: true }); }
process.exit(failed ? 1 : 0);
