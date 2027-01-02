"""who.py <now.jsonl> <before.jsonl>: for each document that read alike and is now refused, which of the four readings is missing"""
import json,sys,collections
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,one
c=collections.Counter(); ex={}
with open(sys.argv[1]) as H, open(sys.argv[2]) as B:
    for lh,lb in zip(H,B,strict=True):
        h,b=json.loads(lh),json.loads(lb); assert h['id']==b['id']
        if one(h)!='refused' or one(b)=='refused': continue
        k=(one(b),'missing now: '+','.join(f for f in ('wback','gew','gwback','ggw') if not h.get(f)),'page text '+('same' if h['w']==b['w'] else 'changed'),'go text '+('same' if h.get('gw')==b.get('gw') else 'changed'),(h.get('ggwerr') or h.get('gewwriteerr') or h.get('gewerr') or h.get('gwerr') or h.get('gwbackerr') or '')[:170])
        c[k]+=1; ex.setdefault(k,(h['id'],h['w'],b.get('gw'),h.get('gw')))
for k,v in c.most_common(): print(v,*k,sep=' | '); print('    ',*[json.dumps(x) for x in ex[k]],sep='\n      ')
