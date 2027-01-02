import json,sys,collections
sys.path.insert(0,'x')
from judge import same
c=collections.Counter(); ex={}
for l in open('gone.jsonl'):
    h,o=json.loads(l)
    k=(same(o['g'],o['pm'])+'->'+same(h['g'],h['pm']),
       'Go reads page text: '+same(o['pm'],o.get('gew'))+'->'+same(h['pm'],h.get('gew')),
       'editor and Go agree on page text: '+same(o.get('wback'),o.get('gew'))+'->'+same(h.get('wback'),h.get('gew')))
    c[k]+=1; ex.setdefault(k,[]).append((len(h['md']),h['id'],h['md'],h['w'],h['gw']))
for k,v in c.most_common():
    print(v,k)
    for n,i,m,w,gw in sorted(ex[k])[:6]: print('   ',i,json.dumps(m)[:200],'\n       page writes',json.dumps(w)[:200],'\n       Go writes  ',json.dumps(gw)[:200])
