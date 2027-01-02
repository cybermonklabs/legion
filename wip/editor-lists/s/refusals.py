import json,sys,collections
c=collections.Counter(); ex={}
for l in open(sys.argv[1]):
    r=json.loads(l); e=r.get('gewwriteerr') or r.get('gewerr')
    if not e: c[('ok',r['id'].split('|')[0])]+=1; continue
    i=r['id'].split('|'); k=(e[22:60],i[0],i[3]); c[k]+=1
    if k not in ex or len(r['w'])<len(ex[k][1]): ex[k]=(r['id'],r['w'])
for k,n in sorted(c.items(),key=str): print(n,*k,sep=' | ',end=''); print('   ',*map(json.dumps,ex.get(k,())))
