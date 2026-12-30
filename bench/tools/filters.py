import re,glob,sys,urllib.request,collections,os
import adblock
fs=adblock.FilterSet()
for p in glob.glob('extra/easylist*')+(glob.glob('extra/secure*') if len(sys.argv)>1 else []): fs.add_filters(open(p).read().splitlines())
E=adblock.Engine(fs); T=collections.Counter(); hits=[]
M={'script':'script','image':'image','style':'stylesheet','font':'font','empty':'xmlhttprequest','iframe':'subdocument','document':'document','video':'media'}
src={k:v for k,v in __import__('json').load(open('sites.json')).items()}
for f in glob.glob('out/req-*.log'):
    s=f.split('req-')[1][:-4]; c=collections.Counter()
    for l in open(f):
        m=re.search(r'REQ (\d+) (\S*) (\S*) in=(\d+) out=(\d+) headers=(\d+) (.*)',l)
        if not m: continue
        st,d,ct,i,o,h,u=m.groups(); o=int(o); c['n']+=1; c['body']+=o; c['hdr']+=int(h)
        r=E.check_network_urls(u,src[s],M.get(d,'other'))
        if r.matched and d!='document': c['blocked']+=o; c['blocked_n']+=1; hits.append((o,s,u))
    print(s,dict(c)); T+=c
print(dict(T))
for h in sorted(hits,reverse=True)[:25]: print(h[0]//1000,h[1],h[2][:120])
