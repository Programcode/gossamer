import json,sys
R=json.load(open(sys.argv[1]))
for s in sorted({r['site'] for r in R}):
    d={(r['mode'],r['visit']):r for r in R if r['site']==s}
    if ('direct',1) not in d: continue
    D={i[0].split('?')[0]:i for i in d['direct',1]['imgs'] if i[1]>1 and i[2]>1 and i[3]>0}
    for (m,v),r in d.items():
        if m=='direct' or v!=1: continue
        G={i[0].split('?')[0]:i for i in r['imgs'] if i[1]>1 and i[2]>1}
        miss=[(k[-50:],D[k][1:]) for k in D if not(k in G and G[k][3]>0)]
        vis=[x for x in miss if len(x[1])>6 and x[1][6] and 0<=x[1][4]<412]
        print(s,m,'direct',len(D),'ok',sum(1 for i in G.values() if i[3]>0),'missing',len(miss),'missing AND visible in view',len(vis),vis[:4])
    for k,r in d.items(): print('   ',k,'errs',[e[:100] for e in r.get('errors',[])][:4])
