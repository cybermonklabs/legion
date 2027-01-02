"""newref.py <before dir> <now dir> [set]...: what the newly refused page texts were before"""
import gzip,json,sys,collections
sys.path.insert(0,'/legion/scratch/tmp/el'); sys.path.insert(0,'/legion/scratch/tmp/el/cl')
from two import page,sh
src=open('/legion/scratch/tmp/el/cl/three.py').read(); ns={}
exec(src[src.index('def words'):src.index('B,N=')],ns); stored=ns['stored']
c=collections.Counter(); ex={}
for name in sys.argv[3:]:
    with gzip.open(f'{sys.argv[2]}/{name}.jsonl.gz','rt') as H, gzip.open(f'{sys.argv[1]}/{name}.jsonl.gz','rt') as B:
        for lh,lb in zip(H,B,strict=True):
            h,b=json.loads(lh),json.loads(lb)
            if not(page(b)=='stored' and page(h)=='refused'): continue
            two='p(),p()' in sh(h['pm'])
            k=(name,'before: '+stored(b,'gew','gewwriteerr'),'two empty paragraphs' if two else 'one',(h.get('gewwriteerr') or h.get('gewerr'))[16:70]); c[k]+=1
            if k not in ex or len(h['w'])<len(ex[k][1]): ex[k]=(h['id'],h['w'],b['w'],sh(h['pm']))
for k,v in sorted(c.items()): print(v,*k,sep=' | '); print(*('      '+json.dumps(x)[:230] for x in ex[k]),sep='\n')
