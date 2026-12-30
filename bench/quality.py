"""What each proxy's image looks like on the phone, and what it costs.

Every image is scored at its real layout size from the direct run: the original
scaled to device pixels against the proxy's output scaled to the same pixels.

  python quality.py out/base.json --as2c path/to/as2c --q 50 [--dpr 2] [--n 60]
"""
import argparse, io, json, os, random, statistics as st, subprocess, sys, tempfile, time
from concurrent.futures import ThreadPoolExecutor
from PIL import Image

ap = argparse.ArgumentParser()
ap.add_argument("results"); ap.add_argument("--as2c", required=True); ap.add_argument("--q", default="50"); ap.add_argument("--dpr", default="2")
ap.add_argument("--n", type=int, default=60); ap.add_argument("--skip-ref", action="store_true"); ap.add_argument("--show", type=int, default=0)
a = ap.parse_args()
here = os.path.dirname(os.path.abspath(__file__)); DPR = 2.625
seen, items = set(), []
for r in json.load(open(a.results)):
    if r["mode"] != "direct": continue
    d = f"{here}/corpus/{r['site']}/"
    idx = {}
    for l in open(d + "index.jsonl"):
        e = json.loads(l)
        if e["status"] == 200: idx[e["url"]] = e
    for src, w, h, nat, done in r.get("imgs", []):
        e = idx.get(src)
        if not e or w < 40 or h < 20 or e["body"] in seen or e["size"] < 2000: continue
        seen.add(e["body"]); p = d + "body/" + e["body"]
        try:
            im = Image.open(p); im.load()
            if getattr(im, "n_frames", 1) > 1 or im.format not in ("JPEG", "PNG", "WEBP", "AVIF"): continue
        except Exception: continue
        items.append(dict(p=p, dw=round(w * DPR), site=r["site"], size=e["size"], fmt=im.format))
random.Random(7).shuffle(items); items = items[: a.n]
tmp = tempfile.mkdtemp(prefix="gsm-q-", dir="/dev/shm")

def rgb(im):
    if im.mode in ("RGBA", "LA", "P"):
        im = im.convert("RGBA"); bg = Image.new("RGBA", im.size, (255, 255, 255, 255)); return Image.alpha_composite(bg, im).convert("RGB")
    return im.convert("RGB")
def at(im, w):
    w = max(w, 16); return rgb(im).resize((w, max(16, round(im.height * w / im.width))), Image.LANCZOS)
def score(i, b, tag):
    it = items[i]; p = f"{tmp}/{i}-{tag}.png"
    ref = Image.open(f"{tmp}/{i}-ref.png"); out = rgb(Image.open(io.BytesIO(b))).resize(ref.size, Image.BICUBIC); out.save(p, compress_level=0)
    o = subprocess.run([a.as2c, f"{tmp}/{i}-ref.png", p], capture_output=True, text=True)
    os.remove(p)
    try: return float(o.stdout.split()[-1])
    except Exception: print(o.stdout, o.stderr, file=sys.stderr); return float("nan")
def theirs(b):  # addon.py at its default quality of 20
    im = Image.open(io.BytesIO(b)); o = io.BytesIO(); im.save(o, format="AVIF", quality=round(24 + .6 * 20), speed=8, save_all=True); return o.getvalue()
def row(name, sizes, scores, ms):
    s = sorted(scores); print(f"{name:22} {sum(sizes)/1e3:9.0f} KB   mean {st.mean(s):6.2f}  median {st.median(s):6.2f}  p10 {s[len(s)//10]:6.2f}   {sum(ms)/len(ms):6.0f} ms/image", flush=True)

pool = ThreadPoolExecutor(3)
def mk(i): it = items[i]; at(Image.open(it["p"]), it["dw"]).save(f"{tmp}/{i}-ref.png", compress_level=0)
list(pool.map(mk, range(len(items))))
print(len(items), "images, originals", round(sum(i["size"] for i in items) / 1e3), "KB")
if not a.skip_ref:
    outs, ms = [], []
    for it in items:
        b = open(it["p"], "rb").read(); t = time.time(); outs.append(theirs(b)); ms.append((time.time() - t) * 1e3)
    row("arachnidium", [len(o) for o in outs], list(pool.map(lambda i: score(i, outs[i], "t"), range(len(items)))), ms)
for dpr in map(float, a.dpr.split(",")):
    for q in map(int, a.q.split(",")):
        jobs = [dict(In=it["p"], Out=f"{tmp}/{i}.o", Width=round(it["dw"] * min(1, dpr / DPR)), Quality=q) for i, it in enumerate(items)]
        json.dump(jobs, open(f"{tmp}/l", "w"))
        r = subprocess.run([os.environ["GOSSAMER_TEST"], "-test.run", "TestBatch"], env={**os.environ, "GOSSAMER_BATCH": f"{tmp}/l"}, capture_output=True, text=True)
        if r.returncode: sys.exit(r.stdout + r.stderr)
        res = json.load(open(f"{tmp}/l.out"))
        sc = list(pool.map(lambda i: score(i, open(f"{tmp}/{i}.o", "rb").read(), "g"), range(len(items))))
        row(f"gossamer q{q} dpr{dpr:g}", [x["Size"] for x in res], sc, [x["Ms"] for x in res])
        for i in sorted(range(len(items)), key=lambda i: sc[i])[: a.show]: print("   ", round(sc[i], 1), items[i]["fmt"], items[i]["size"], "->", res[i]["Size"], res[i]["Type"], "disp", items[i]["dw"], items[i]["p"][-60:])
subprocess.run(["rm", "-r", tmp])
