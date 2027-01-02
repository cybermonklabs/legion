"""three.py <before dir> <now dir>: the three numbers that must be 0, for each set; reads line by line"""
import gzip,json,sys,os,collections
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,one,sh
def words(d):
    o=[]
    def walk(n):
        if n.get('type')=='text': o.append(n['text'])
        for c in n.get('content') or []: walk(c)
    walk(d); return ''.join(o)
def blocks(d):
    def walk(n):
        kids=[walk(c) for c in n.get('content') or [] if c.get('type')!='text']
        return n['type']+'('+','.join(k for k in kids if k!='paragraph()' )+')'
    return walk(d)
def stored(r,f,err):
    if not r.get(f) or r.get(err): return 'refused'
    return 'words lost' if words(r[f])!=words(r['pm']) else 'other blocks' if blocks(r[f])!=blocks(r['pm']) else 'kept'
B,N=sys.argv[1:3]; total=collections.Counter()
for name in sorted(x for x in os.listdir(N) if x.endswith('.jsonl.gz') and '.err.' not in x):
    c=collections.Counter(); ex=collections.defaultdict(list)
    with gzip.open(f'{N}/{name}','rt') as H, gzip.open(f'{B}/{name}','rt') as G:
        nows,befores={}, {}
        for lh,lb in zip(H,G,strict=True):
            h,b=json.loads(lh),json.loads(lb); assert h['id']==b['id'],(name,h['id'],b['id']); c['documents']+=1
            if page(b)=='stored' and page(h)=='refused': k='1 page text newly refused'; c[k]+=1; ex[k].append((h['id'],b['w'],h['w'],h.get('gewwriteerr') or h.get('gewerr')))
            if one(b)=='one' and one(h)!='one': k='2 read alike, now '+one(h); c[k]+=1; ex[k].append((h['id'],b['w'],h['w'],b.get('gw'),h.get('gw'),h.get('ggwerr') or ''))
            if one(b)=='refused' and one(h)=='two': c['- refused, now two']+=1
            if one(b)!='one' and one(h)=='one': c['+ now alike']+=1
            for who,f,e in (('page text','gew','gewwriteerr'),('server text','gwback','gwwriteerr')):
                x,y=stored(b,f,e),stored(h,f,e)
                if x!=y: c[f'  {who}: {x} -> {y}']+=1
                if y in('words lost','other blocks') and x in('refused','kept'): k=f'3 {who} newly damaged: {x} -> {y}'; c[k]+=1; ex[k].append((h['id'],b['w'],h['w'],b.get('gw'),h.get('gw'),sh(h['pm']),sh(h[f])))
    print('==',name[:-9]); [print(f'{v:7}',k) for k,v in sorted(c.items())]
    for k,v in ex.items():
        total[k]+=len(v); print('   ',k)
        for t in sorted(v,key=lambda t:len(t[1]))[:4]: print(*('        '+json.dumps(z)[:300] for z in t),sep='\n'); print()
print('TOTAL',dict(total))
