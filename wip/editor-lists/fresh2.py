"""fresh2.py <now.jsonl> <before.jsonl>: documents that were refused and now read as two; what was refused, and which of the four readings differs from the document"""
import json,sys,collections
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,one,sh
from judge import norm
c=collections.Counter(); ex={}
with open(sys.argv[1]) as H, open(sys.argv[2]) as B:
    for lh,lb in zip(H,B,strict=True):
        h,b=json.loads(lh),json.loads(lb); assert h['id']==b['id']
        if not(one(b)=='refused' and one(h)=='two'): continue
        want=norm(h['pm']); off=','.join(f for f in ('wback','gew','gwback','ggw') if norm(h[f])!=want) or 'none'
        k=('refused before: '+','.join(f for f in ('wback','gew','gwback','ggw') if not b.get(f)),'off now: '+off,'page text '+('same' if h['w']==b['w'] else 'changed'),'go text '+('same' if h.get('gw')==b.get('gw') else 'changed'))
        c[k]+=1; ex.setdefault(k,[]).append((len(h['w']),h['id'],h['w'],h.get('gw'),*(f+' '+sh(h[f]) for f in ('pm','wback','gew','gwback','ggw'))))
for k,v in c.most_common(): print(v,*k,sep=' | '); print(*['      '+json.dumps(x) for x in min(ex[k])[1:]],sep='\n'); print('      ids:',' ; '.join(x[1] for x in ex[k][:12]))
