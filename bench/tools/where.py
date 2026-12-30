import json,sys,collections,re
R=json.load(open(sys.argv[1])); V=int(sys.argv[2]) if len(sys.argv)>2 else 1
T=collections.Counter(); top=[]
for r in R:
    if r['mode']!='gossamer' or r['visit']!=V: continue
    s=sum(r['bodies'].values()); T['down']+=r['down']; T['bodies(unique)']+=s; T['types']+=sum(r['types'].values())
    for k,v in r['types'].items(): T['t:'+k]+=v
    print(r['site'],'down',r['down']//1000,'types',sum(r['types'].values())//1000,'uniq',s//1000,'conns',r['conns'],'reqs',len(r['bodies']))
    top+=[(b,r['site'],u) for u,b in r['bodies'].items()]
print({k:v//1000 for k,v in T.most_common()})
for b,s,u in sorted(top,reverse=True)[:45]: print(b//1000,s,u[:135])
