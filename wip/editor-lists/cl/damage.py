"""damage.py <before dir> <now dir>: for each newly refused page text, how its stored words differed before"""
import gzip,json,sys,os,collections
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,sh
src=open('/legion/scratch/tmp/el/cl/three.py').read(); ns={}
exec(src[src.index('def words'):src.index('B,N=')],ns); words,stored,blocks=ns['words'],ns['stored'],ns['blocks']
B,N=sys.argv[1:3]; c=collections.Counter(); ex=collections.defaultdict(list); kept=0
for f in sorted(x for x in os.listdir(N) if x.endswith('.jsonl.gz') and '.err.' not in x):
    with gzip.open(f'{N}/{f}','rt') as H, gzip.open(f'{B}/{f}','rt') as G:
        for lh,lb in zip(H,G,strict=True):
            h,b=json.loads(lh),json.loads(lb)
            if stored(b,'gew','gewwriteerr')=='kept' and stored(h,'gew','gewwriteerr')=='refused': kept+=1
            if not(page(b)=='stored' and page(h)=='refused'): continue
            x,y=words(b['pm']),words(b['gew']); err=h.get('gewwriteerr') or h.get('gewerr')
            kind='spacing only' if x==y and blocks(b['gew'])==blocks(b['pm']) else 'moved blocks' if x==y else 'an asterisk in the words' if y.replace('*','')==x and '*' not in x else 'an asterisk and line breaks' if ''.join(y.replace('*','').split())==''.join(x.split()) else 'other words'
            k=(kind,err[22:90]); c[k]+=1; ex[k].append((len(b['w']),b['w'],h['w'],sh(b['pm']),sh(b['gew']),err))
print('kept before (spacing alone may be lost), refused now:',kept)
for k,v in c.most_common():
    print(v,*k,sep=' | ')
    for t in sorted(ex[k])[:3]: print(*('      '+json.dumps(z)[:260] for z in t[1:]),sep='\n'); print()
