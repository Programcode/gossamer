"""Same requests, both pipelines: what Arachnidium's own functions make of every
response Gossamer's pages asked for. Removes the advantage a broken page has.
Run with Arachnidium's venv and its bun-api listening on :3000."""
import sys, os, json, glob, re, types, collections, time
ref = os.environ['ARACHNIDIUM']; here = os.getcwd()
out = collections.defaultdict(lambda: [0, 0, 0, 0])
os.chdir(ref); sys.path.insert(0, ref)
import mitmproxy.http, mitmproxy.dns, mitmproxy.addonmanager
import addon
addon.ENABLE_GUI = False; addon.USE_SPECULATIVE_CACHE = False
ACC = {'image': 'image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8'}
for f in sorted(glob.glob(here + '/out/req-*.log')):
    s = f.split('req-')[1][:-4]; d = f'{here}/corpus/{s}/'; idx = {}; path = {}
    for l in open(d + 'index.jsonl'):
        e = json.loads(l)
        if e['status'] == 200 and e['method'] == 'GET': idx.setdefault(e['url'], e); path.setdefault(e['url'].split('?')[0], e)
    memo = {}
    for l in open(f):
        m = re.search(r'REQ 200 (\S*) (\S*) in=(\d+) out=(\d+) headers=\d+ (\S+)', l)
        if not m: continue
        dest, ct, i, o, u = m.groups(); e = idx.get(u) or path.get(u.split('?')[0])
        if not e: continue
        if ct.startswith('clip/'):
            his = int(i); kind = 'video'  # untouched by Arachnidium
        else:
            kind = 'image' if ct.startswith('image/') and 'svg' not in ct else 'text and fonts'
            if e['body'] not in memo:
                h = [(k.encode(), v.encode()) for k, vs in e['header'].items() for v in vs]
                raw = open(d + 'body/' + e['body'], 'rb').read()
                rq = mitmproxy.http.Request.make('GET', u, headers={'accept': ACC.get(dest, '*/*'), 'accept-encoding': 'gzip, deflate, br, zstd'})
                fl = types.SimpleNamespace(request=rq, response=mitmproxy.http.Response(b'HTTP/1.1', 200, b'OK', mitmproxy.http.Headers(h), raw, None, 0, 0), is_replay=None)
                try: addon.response(fl); memo[e['body']] = len(fl.response.raw_content)
                except Exception: memo[e['body']] = len(raw)
            his = memo[e['body']]
        for k in (s, 'ALL ' + kind, 'ALL'):
            t = out[k]; t[0] += int(i); t[1] += his; t[2] += int(o); t[3] += 1
print(f"{'':20}{'origin KB':>12}{'arachnidium':>13}{'gossamer':>10}{'ratio':>7}")
for k, (i, h, o, n) in out.items(): print(f'{k:20}{i//1000:12}{h//1000:13}{o//1000:10}{h/max(o,1):7.2f}  {n} responses')
