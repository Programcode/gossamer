import json,sys
R=json.load(open(sys.argv[1])); site=sys.argv[2]; n=int(sys.argv[3]) if len(sys.argv)>3 else 12
for r in R:
    if r['site']!=site: continue
    im=r.get('imgs',[]); vis=[i for i in im if i[1]>1 and i[2]>1]
    print('==',r['mode'],'v',r['visit'],round(r['down']/1e6,2),'MB; imgs ok',sum(1 for i in vis if i[3]>0),'/',len(vis),'h',r.get('height'))
    for u,b in sorted(r['bodies'].items(),key=lambda x:-x[1])[:n]: print('  ',b//1000,'K',u[:150])
