import json,collections,sys
from two import page,one,sh
c=collections.Counter(); t=collections.Counter(); ex={}
for h,b in zip(open(sys.argv[1]),open('jr/empties.before.jsonl'),strict=True):
    h=json.loads(h); b=json.loads(b); assert h['id']==b['id']
    k=(page(b)+'/'+one(b),page(h)+'/'+one(h)); t[k]+=1
    if k[0].startswith('stored') and not k[1].startswith('stored') or k[0].endswith('/one') and not k[1].endswith('/one') or k[1].endswith('two') and not k[0].endswith('two'):
        e,l,hn,bl=h['id'].split('|'); c[(k,e,hn)]+=1; ex.setdefault((k,e,hn),(h['id'],b['w'],h['w'],h.get('gw'),h.get('gewwriteerr')))
for k,v in sorted(t.items()): print(v,k)
print('BAD',sum(c.values()))
for k,v in c.most_common(30): print(v,k,*(json.dumps(x)[:200] for x in ex[k]),sep='\n    ' if v else '')
