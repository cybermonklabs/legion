import json,sys,collections,re
rows=[json.loads(l) for l in open(sys.argv[1])]
c=collections.Counter(); seen=set(); out=[]
for r in rows:
    if r['after'][0]=='same': continue
    q=bool(re.search(r'>[ \t>]*([-+*]|\d+[.)])([ \t\n>]|$)|([-+*]|\d+[.)])[ \t]+>|>',r['md']))
    c[r['after'][0],r['after'][1],tuple(r['go']),'quote' if q else 'none']+=1
    if r['after'][0]=='spread' and q and r['md'] not in seen: seen.add(r['md']); out.append(r)
for k,n in c.most_common(): print(n,*k)
out.sort(key=lambda r:len(r['md'])); print(len(out),'texts with > and only other spacing')
for r in out[:int(sys.argv[2])]: print(json.dumps(r['md'],ensure_ascii=False)[:160],'->',json.dumps(r['w'],ensure_ascii=False)[:160], '| go' , json.dumps(r['gw'],ensure_ascii=False)[:160] if r['gw'] else None, '' if r['after'][1]==r['after'][0] else r['after'])
