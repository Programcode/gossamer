// Tap to play in a real browser: nothing downloads before the tap, everything plays after it.
// Gossamer only looks into port 443, so this runs in containers: sh tap.sh
import { execFileSync, spawn } from 'node:child_process'; import fs from 'node:fs'; import https from 'node:https';
import { phone, quietly, sleep } from './browser.mjs';
const T = '/shared', sh = (c, ...a) => execFileSync(c, a, { cwd: T, stdio: 'ignore' });
const port = 443, host = 'clips.test', origin = `https://${host}`; let proxy, p, bad = 0;
const check = (name, ok, got = '') => { console.log(ok ? 'ok  ' : 'FAIL', name, ok ? '' : got); if (!ok) bad++; };
if (process.argv[2] === 'origin') { // Gossamer refuses to talk to its own machine, so the site gets another one
  sh('openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', 'k.pem', '-out', 'c.pem', '-days', '2', '-subj', '/CN=' + host, '-addext', 'subjectAltName=DNS:' + host);
  sh('ffmpeg', '-v', 'error', '-f', 'lavfi', '-i', 'testsrc=s=640x360:d=3', '-pix_fmt', 'yuv420p', '-movflags', '+faststart', 'clip.mp4');
  sh('ffmpeg', '-v', 'error', '-f', 'lavfi', '-i', 'testsrc2=s=640x360:d=3', '-pix_fmt', 'yuv420p', '-movflags', 'frag_keyframe+empty_moov+default_base_moof', 'mse.mp4');
  sh('ffmpeg', '-v', 'error', '-i', 'clip.mp4', '-frames:v', '1', 'poster.png');
  const box = 'position:absolute;left:0;width:320px;height:180px;top:';
  const small = 'position:absolute;left:330px;width:80px;height:45px;top:'; // in view, or Chrome itself pauses them
  const page = `<!doctype html><html><head><title>t</title><meta name=viewport content="width=device-width"></head><body style="margin:0">
<video id=html style="${box}0" autoplay muted loop playsinline src="/clip.mp4?a"></video>
<video id=js style="${box}190px" muted playsinline poster="/poster.png"><source src="/clip.mp4?b" type="video/mp4"></video>
<video id=mse style="${box}380px" muted playsinline poster="/poster.png"></video>
<a href="#gone" id=link style="${box}570px;z-index:2"></a><video id=linked style="${box}570px" autoplay muted src="/clip.mp4?c"></video>
<div id=over style="${box}760px;z-index:2"></div>
<div style="position:absolute;left:330px;top:0"><button id=play>go</button></div>
<video id=button preload=none style="${small}60px" muted playsinline src="/clip.mp4?e" poster="/poster.png"></video>
<video id=hero style="${box}1140px" autoplay muted src="/clip.mp4?f" poster="/poster.png"></video><div style="${box}1140px;z-index:2"><button id=accept style="width:100px;height:60px">yes</button></div>
<video id=own style="${box}1710px" controls autoplay muted src="/clip.mp4?h"></video>
<div id=host><template shadowrootmode=open><video autoplay muted src="/clip.mp4?texture2" style="${small}210px"></video></template></div>
<video id=swap style="${box}2090px" muted></video>
<video id=camera style="${small}110px" autoplay muted playsinline></video><video id=call style="${small}160px" muted playsinline></video>
<script nonce=abc>
const $ = id => document.getElementById(id); window.refused = 0
$('js').play().catch(e => refused += e.name === 'NotAllowedError')
const ms = new MediaSource; ms.onsourceopen = async () => { const b = ms.addSourceBuffer('video/mp4; codecs="avc1.64001e"'); b.appendBuffer(await (await fetch('/mse.mp4')).arrayBuffer()) }
$('mse').src = URL.createObjectURL(ms); $('mse').play().catch(e => refused += e.name === 'NotAllowedError')
const v = document.createElement('video'); v.id = 'dom'; v.muted = true; v.style = '${box}760px'; v.setAttribute('autoplay', ''); v.src = '/clip.mp4?d'; document.body.append(v)
const source = u => { const m = new MediaSource; m.onsourceopen = () => window.opened = u; return URL.createObjectURL(m) }
$('swap').src = source(1); setTimeout(() => $('swap').src = source(2), 300)
window.accepted = 0; $('accept').onclick = () => { // a consent button after which the page brings its clips
  accepted++; for (const i of [1, 2, 3, 4]) { const v = document.createElement('video'); v.className = 'late'; v.muted = v.autoplay = true; v.style = '${small}' + (1140 + i * 50) + 'px'; v.src = '/clip.mp4?late' + i; document.body.append(v) }
}
$('play').onpointerup = () => { const probe = document.createElement('video'); probe.muted = true; probe.src = '/clip.mp4?texture3'; probe.play().catch(() => {}); $('button').play().catch(e => refused = e.name) }
const c = document.createElement('canvas'), x = c.getContext('2d'); setInterval(() => x.fillRect(Math.random() * 99, 9, 9, 9), 50)
$('camera').srcObject = c.captureStream(); $('call').srcObject = c.captureStream(); $('call').play().catch(e => refused = 'call ' + e.name)
const tex = window.texture = document.createElement('video'); tex.muted = true; tex.loop = true; tex.src = '/clip.mp4?texture'; tex.play().catch(e => refused = 'texture ' + e.name)
const again = document.createElement('video'); again.id = 'again'; again.style = '${box}1520px'; again.src = '/clip.mp4?g'; again.preload = 'none'; document.body.append(again)
again.play().catch(() => { again.muted = true; again.play().catch(e => window.retried = e.name) })
window.scripts = document.head.querySelectorAll('script').length
</script></body></html>`;
  https.createServer({ key: fs.readFileSync(T + '/k.pem'), cert: fs.readFileSync(T + '/c.pem') }, (q, r) => {
    const f = new URL(q.url, origin).pathname;
    if (f === '/') return r.writeHead(200, { 'content-type': 'text/html', 'content-security-policy': "default-src 'self'; script-src 'nonce-abc'; style-src 'unsafe-inline'; media-src 'self' blob:" }).end(page);
    if (!fs.existsSync(T + f)) return r.writeHead(404).end();
    r.writeHead(200, { 'content-type': f.endsWith('png') ? 'image/png' : 'video/mp4' }).end(fs.readFileSync(T + f));
  }).listen(port);
  fs.writeFileSync(T + '/ready', '');
  await new Promise(() => {});
}
try {
  for (let i = 0; i < 80 && !fs.existsSync(T + '/ready'); i++) await sleep(250);
  fs.mkdirSync('/tmp/d'); fs.writeFileSync('/tmp/d/config.json', JSON.stringify({ listen: '127.0.0.1:8080', wireguard: '', dashboard: '', upstream_ca: T + '/c.pem' }));
  proxy = spawn(new URL('../gossamer', import.meta.url).pathname, ['-data', '/tmp/d'], { stdio: ['ignore', 'ignore', 'inherit'] });
  for (let i = 0; i < 40 && !fs.existsSync('/tmp/d/ca.pem'); i++) await sleep(250);
  await sleep(1500);
  p = await phone('http://127.0.0.1:8080', '/tmp/d/ca.pem', ['--autoplay-policy=document-user-activation-required']);
  const asked = [], errors = []; p.page.on('response', r => r.status() >= 400 && r.text().then(b => console.log('    ', r.status(), r.url(), b.slice(0, 200)), () => {})); p.page.on('request', q => asked.push(q.url().replace(origin, ''))); p.page.on('console', m => m.type() === 'error' && !/favicon/.test(m.location()?.url) && errors.push(m.text())); p.page.on('pageerror', e => errors.push(String(e)));
  if (process.env.DEBUG) await p.page.evaluateOnNewDocument(() => { window.clicks = []; for (const t of ['pointerdown', 'touchend', 'click', 'play', 'playing', 'pause', 'waiting', 'error']) window.addEventListener(t, e => clicks.push(t + ':' + (e.target.id || e.target.nodeName)), true) });
  await p.page.goto(origin, { waitUntil: 'load' }); await sleep(2500);
  const time = id => quietly(p.page, i => document.getElementById(i).currentTime, id);
  const clips = () => asked.filter(u => /^\/(clip|mse)\.mp4(?!\?texture)/.test(u));
  check('no clip downloads before a tap', clips().length === 0, clips().join());
  check('no errors, the policy lets the script in', errors.length === 0, errors.join(' | '));
  check('the page hears the usual refusal', await quietly(p.page, () => refused) === 2);
  check('a clip without a picture gets its first frame', await quietly(p.page, async () => { const i = new Image; i.src = document.getElementById('html').poster; await i.decode().catch(() => {}); return i.naturalWidth }) >= 320, await quietly(p.page, () => document.getElementById('html').poster));
  check('its own tag is gone', await quietly(p.page, () => scripts) === 0);
  check('cameras and calls play', await time('camera') > 0 && await time('call') > 0, [await time('camera'), await time('call')]);
  check('a video used as a texture plays', await quietly(p.page, () => texture.currentTime) > 0);
  check('muting after a refusal is refused too', await quietly(p.page, () => window.retried) === 'NotAllowedError');
  check('a clip in a shadow root still plays', await quietly(p.page, () => document.getElementById('host').shadowRoot.querySelector('video').currentTime) > 0);
  check('a replaced stream opens the new one', await quietly(p.page, () => window.opened) === 2 && !await quietly(p.page, () => document.getElementById('swap').error));
  check('a player with controls keeps them all', await quietly(p.page, () => { const v = document.getElementById('own'); return v.controls && !('gossamer' in v.dataset) && !v.autoplay }));
  if (process.env.SHOT) await p.page.screenshot({ path: process.env.SHOT });
  for (const [id, y] of [['html', 90], ['js', 280], ['mse', 470], ['dom', 850]]) { await p.page.touchscreen.tap(160, y); 
    if (process.env.DEBUG) console.log(await quietly(p.page, async i => { const v = document.getElementById(i); const st = () => [v.paused, v.readyState, v.networkState, v.currentTime, v.controls, v.preload, v.muted, v.error?.message, v.currentSrc.slice(0, 40)].join(' '); const a = st(); await new Promise(r => setTimeout(r, 1500)); return a + '\n' + st() + '\n' + clicks.join(' ') }, id));
    for (let i = 0; i < 25 && !(await time(id) > 0.2); i++) await sleep(200);
    check(`${id}: a tap plays it`, await time(id) > 0.2, await time(id) + ' ' + errors.join(' | ')); }
  await p.page.touchscreen.tap(345, 10); await sleep(3000);
  check('the page\'s own play button works', await time('button') > 0.2, await quietly(p.page, () => refused));
  await quietly(p.page, () => { const v = document.getElementById('button'); v.pause(); return v.play().then(() => 0, e => refused = 'again ' + e.name) });
  check('a clip that has played may play again', await quietly(p.page, () => !document.getElementById('button').paused), await quietly(p.page, () => refused));
  await quietly(p.page, () => scrollTo(0, 1000)); await sleep(5500);
  const y = await quietly(p.page, () => document.getElementById('accept').getBoundingClientRect().top);
  await p.page.touchscreen.tap(40, y + 20); await sleep(500);
  check('a button over a clip gets the first tap', await quietly(p.page, () => accepted) === 1 && await time('hero') === 0, await quietly(p.page, () => accepted));
  await sleep(2000); const late = await quietly(p.page, () => [...document.querySelectorAll('.late')].filter(v => v.currentTime > 0).length);
  check('one tap starts at most one clip', late <= 1, late);
  await quietly(p.page, () => scrollTo(0, 0)); await sleep(300);
  await p.page.touchscreen.tap(160, 660); await sleep(500);
  check('a link over a clip still works', p.page.url().endsWith('#gone') && await time('linked') === 0, p.page.url());
} catch (e) { check('ran to the end', false, e.stack); } finally { await p?.close(); if (proxy) { proxy.kill('SIGKILL'); await sleep(300); } }
process.exit(bad ? 1 : 0);
