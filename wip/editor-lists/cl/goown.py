"""goown.py <before dir> <now dir>: what Go's own writer does with the newly refused documents"""
import gzip,json,sys,os,collections
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,sh
src=open('/legion/scratch/tmp/el/cl/three.py').read(); ns={}
exec(src[src.index('def words'):src.index('B,N=')],ns); words,blocks=ns['words'],ns['blocks']
def items(d):
    n=[0]
    def w(x):
        n[0]+=x.get('type')=='list_item'
        for c in x.get('content') or []: w(c)
    w(d); return n[0]
def read(d,pm):
    if not d: return 'not read'
    return 'right' if sh(d)==sh(pm) else 'words lost' if words(d)!=words(pm) else 'items lost' if items(d)!=items(pm) else 'other blocks' if blocks(d)!=blocks(pm) else 'same words, blocks and items'
B,N=sys.argv[1:3]
for label,use in (('at 11f6c67980',0),('at 3fc5d13067',1)):
    c=collections.Counter(); ex={}
    for f in sorted(x for x in os.listdir(N) if x.endswith('.jsonl.gz') and '.err.' not in x):
        with gzip.open(f'{N}/{f}','rt') as H, gzip.open(f'{B}/{f}','rt') as G:
            for lh,lb in zip(H,G,strict=True):
                h,b=json.loads(lh),json.loads(lb)
                if not(page(b)=='stored' and page(h)=='refused'): continue
                r=(b,h)[use]; two='p(),p()' in sh(h['pm'])
                k=('two empty' if two else 'one empty','Go writes' if r.get('gw') else 'Go refuses: '+(r.get('gwriteerr') or r.get('gerr') or '')[22:90],'Go reads its text: '+read(r.get('ggw'),r['pm'])+(' REFUSED '+r['ggwwriteerr'][22:70] if r.get('ggwwriteerr') else ''),'page reads it: '+read(r.get('gwback'),r['pm']))
                c[k]+=1
                if k not in ex or len(r.get('gw') or '')<len(ex[k][0] or ''): ex[k]=(r.get('gw'),sh(r['pm']),sh(r['ggw']) if r.get('ggw') else None,sh(r['gwback']) if r.get('gwback') else None)
    print('##',label)
    for k,v in c.most_common(): print(v,*k,sep=' | '); print(*('      '+json.dumps(z)[:220] for z in ex[k]),sep='\n')
