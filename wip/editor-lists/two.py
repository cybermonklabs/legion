"""two.py <now.jsonl> <before.jsonl>: newly refused, and newly two documents (from one, or from refused); reads line by line"""
import json,sys,collections,os
sys.path.insert(0,os.environ['TMPDIR']+'/el/probe')
from judge import norm
def page(r): return 'stored' if r.get('gew') and not (r.get('gewwriteerr') or r.get('gewerr')) else 'refused'
def one(r):
    f=[norm(r[k]) if r.get(k) else None for k in ('wback','gew','gwback','ggw')]
    if any(x is None for x in f): return 'refused'
    return 'one' if f[0]==f[1]==f[2]==f[3] else 'two'
def sh(n):
    t=n['type']; a=n.get('attrs') or {}
    if t=='text': return repr(n['text'])
    for x,y in (('bullet_list','ul'),('ordered_list','ol'),('list_item','li'),('paragraph','p'),('blockquote','q'),('footnote_definition','fn')): t=t.replace(x,y)
    return t+('+' if a.get('spread') else '')+'('+','.join(sh(c) for c in n.get('content') or [])+')'
if __name__=='__main__':
    c=collections.Counter(); bad=[]; n=0
    with open(sys.argv[1]) as H, open(sys.argv[2]) as B:
        for lh,lb in zip(H,B,strict=True):
            h,b=json.loads(lh),json.loads(lb); assert h['id']==b['id']; n+=1
            x=(page(b),page(h)); y=(one(b),one(h)); c[('page text',)+x]+=1; c[('documents',)+y]+=1
            k='NEWLY REFUSED' if x==('stored','refused') or y==('one','refused') else 'ONE TO TWO' if y==('one','two') else 'REFUSED TO TWO' if y==('refused','two') else None
            if k: bad.append((len(h['w']),k,h['id'],h['md'],b['w'],h['w'],h.get('gw'),b.get('gewwriteerr') or '',h.get('gewwriteerr') or '',*(f'{f} '+sh(h[f]) for f in ('pm','wback','gew','gwback') if h.get(f))))
    print(n,'documents'); [print(f'{v:6}',*k) for k,v in sorted(c.items())]
    bad.sort(key=lambda t:t[0]); print('BAD',len(bad),dict(collections.Counter(t[1] for t in bad)))
    for t in bad[:8]: print(*[json.dumps(z)[:400] for z in t[1:]],sep='\n    ')
