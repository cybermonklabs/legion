"""two.py <now.jsonl> <before.jsonl>: newly refused, and newly two documents"""
import json,sys,collections,os
sys.path.insert(0,os.environ['TMPDIR']+'/el/probe')
from judge import norm
def load(p): return {r['id']:r for r in map(json.loads,open(p))}
H,B=load(sys.argv[1]),load(sys.argv[2])
def page(r): return 'stored' if r.get('gew') and not (r.get('gewwriteerr') or r.get('gewerr')) else 'refused'
def one(r):
    try: f=[norm(r[k]) if r.get(k) else None for k in ('wback','gew','gwback','ggw')]
    except Exception: return 'error'
    if any(x is None for x in f): return 'refused'
    return 'one' if f[0]==f[1]==f[2]==f[3] else 'two'
c=collections.Counter(); bad=[]
for i,h in H.items():
    b=B[i]; x=(page(b),page(h)); y=(one(b),one(h)); c[('page text',)+x]+=1; c[('documents',)+y]+=1
    if x==('stored','refused') or y[0]=='one' and y[1]!='one': bad.append((len(h['w']),i,x,y,b['w'],h['w'],h.get('gw'),h.get('gewwriteerr') or ''))
print(len(H),'documents'); [print(f'{v:6}',*k) for k,v in sorted(c.items())]
bad.sort(key=lambda t:t[0]); print('BAD',len(bad))
for t in bad[:6]: print(*[json.dumps(z)[:330] for z in t[1:]],sep='\n    ')
