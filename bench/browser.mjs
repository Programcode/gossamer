import puppeteer from 'puppeteer-core';
import { execFileSync } from 'node:child_process'; import fs from 'node:fs'; import os from 'node:os'; import path from 'node:path';
export const sleep = ms => new Promise(r => setTimeout(r, ms));
export const sites = JSON.parse(fs.readFileSync(new URL('./sites.json', import.meta.url)));

// A phone: 412x915 at 2.625x, touch, mobile user agent and client hints.
export async function phone(proxy, ca, extra = []) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), `gsm-chrome-${process.pid}-`));
  if (ca) { // trusted the way a phone trusts it, so caching behaves as in real life
    const db = 'sql:' + dir + '/.pki/nssdb'; fs.mkdirSync(dir + '/.pki/nssdb', { recursive: true });
    const cert = fs.readFileSync(ca, 'utf8').match(/-----BEGIN CERTIFICATE-----[^]*?-----END CERTIFICATE-----/)[0]; fs.writeFileSync(dir + '/ca.crt', cert);
    execFileSync(process.env.CERTUTIL || 'certutil', ['-d', db, '-N', '--empty-password']); execFileSync(process.env.CERTUTIL || 'certutil', ['-d', db, '-A', '-t', 'C,,', '-n', 'bench', '-i', dir + '/ca.crt']);
  }
  const b = await puppeteer.launch({
    executablePath: process.env.CHROME || '/usr/bin/google-chrome', headless: true, userDataDir: dir + '/profile', env: { ...process.env, HOME: ca ? dir : process.env.HOME }, acceptInsecureCerts: !ca, protocolTimeout: 120000,
    args: ['--no-sandbox', ...(ca ? [] : ['--ignore-certificate-errors']), '--disable-quic', '--disable-background-networking', '--disable-component-update', '--disable-sync', '--no-first-run',
      '--disable-features=OptimizationHints,MediaRouter,Translate,AcceptCHFrame', '--mute-audio', '--autoplay-policy=no-user-gesture-required',
      ...(proxy ? [`--proxy-server=${proxy}`, '--proxy-bypass-list=<-loopback>'] : []), ...extra],
  });
  const page = await b.newPage();
  const v = (await b.version()).split('/')[1], major = v.split('.')[0];
  const c = await page.createCDPSession();
  await c.send('Emulation.setUserAgentOverride', {
    userAgent: `Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/${major}.0.0.0 Mobile Safari/537.36`, acceptLanguage: 'en-US,en',
    platform: 'Linux armv8l', userAgentMetadata: { brands: [{ brand: 'Chromium', version: major }, { brand: 'Google Chrome', version: major }], fullVersion: v, platform: 'Android', platformVersion: '15.0.0', architecture: '', model: 'Pixel 9', mobile: true },
  });
  await page.setViewport({ width: 412, height: 915, deviceScaleFactor: 2.625, isMobile: true, hasTouch: true });
  return { page, cdp: c, close: async () => { await b.close().catch(() => {}); fs.rmSync(dir, { recursive: true, force: true }); } };
}

// Puppeteer's evaluate counts as a tap by the user, which lets clips play.
export async function quietly(page, fn, ...args) {
  const cdp = page.quiet ??= await page.createCDPSession();
  const r = await cdp.send('Runtime.evaluate', { expression: `(${fn})(...${JSON.stringify(args)})`, awaitPromise: true, returnByValue: true, userGesture: false });
  if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text);
  return r.result.value;
}

// The method from the video: let the page load, scroll slowly to the bottom,
// then quickly back to the top.
export async function visit(page, url, { settle = 2000, maxScreens = 25, step = 450 } = {}) {
  const t0 = Date.now();
  const res = await page.goto(url, { waitUntil: 'load', timeout: 60000 }).catch(e => ({ status: () => String(e).slice(0, 80) }));
  const load = Date.now() - t0;
  await sleep(settle);
  // Dismiss the consent dialog like a person would, or the page stays locked.
  await quietly(page, () => { const re = /^(accept( all)?( cookies)?|agree( and (continue|close))?|i agree|i accept|got it|allow all|continue)$/i;
    const b = [...document.querySelectorAll('button,[role=button]')].find(b => re.test(b.innerText?.trim() || '') && b.getBoundingClientRect().height > 0); b?.click(); }).catch(() => {});
  await sleep(500);
  for (let i = 0; i < 150 && await quietly(page, () => document.readyState).catch(() => '') !== 'complete'; i++) await sleep(200); // some sites reload after consent
  await sleep(settle);
  let screens = 0;
  for (; screens < maxScreens; screens++) {
    const more = await quietly(page, () => { scrollBy(0, innerHeight * 0.9); return scrollY + innerHeight < document.documentElement.scrollHeight - 5; }).catch(() => false);
    await sleep(step);
    if (!more) break;
  }
  await quietly(page, () => scrollTo(0, 0)).catch(() => {});
  await page.waitForNetworkIdle({ idleTime: 1500, timeout: 20000, concurrency: 1 }).catch(() => {}); // slow proxies get to finish
  return { status: res?.status(), load, screens };
}
