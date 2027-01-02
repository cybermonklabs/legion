"""tab.py <now.jsonl> <before.jsonl>: the page text of each document before and now, by kind"""
import json,collections,sys
from two import page,one
c=collections.Counter(); t=collections.Counter(); ex={}
for h,b in zip(open(sys.argv[1]),open(sys.argv[2]),strict=True):
    h=json.loads(h); b=json.loads(b); assert h['id']==b['id']
    k=(page(b)+'/'+one(b),page(h)+'/'+one(h)); t[k]+=1
    bad='NEWLY REFUSED' if k[0][:6]=='stored' and k[1][:6]!='stored' else 'NEWLY TWO' if k[0].endswith('/one') and k[1].endswith('/two') else 'GO REFUSES ITS OWN' if b.get('ggw') and not h.get('ggw') else None
    if bad:
        x=h['id'].split('|'); g=(bad,x[0],x[1] if x[0]=='E' else x[3]); c[g]+=1; ex.setdefault(g,[]); 
        ex[g].append((len(h['w']),h['id'],b['w'],h['w'],h.get('gw'),(h.get('gewwriteerr') or h.get('gewerr') or h.get('ggwerr') or '')[:150]))
for k,v in sorted(t.items()): print(v,k)
print('BAD',sum(c.values()))
for k,v in c.most_common(18): print(v,k); [print('    ',json.dumps(z)[:220]) for z in min(ex[k])[1:]]
