import gzip,json,sys,os
sys.path.insert(0,'/legion/scratch/tmp/el')
from two import page,sh
B,N,out=sys.argv[1:4]; n=0
with open(out,'w') as o:
    for f in sorted(x for x in os.listdir(N) if x.endswith('.jsonl.gz') and '.err.' not in x):
        with gzip.open(f'{N}/{f}','rt') as H, gzip.open(f'{B}/{f}','rt') as G:
            for lh,lb in zip(H,G,strict=True):
                if '"gewwriteerr": ""' in lh and '"gewwriteerr":""' in lh: continue
                h,b=json.loads(lh),json.loads(lb)
                if page(b)=='stored' and page(h)=='refused':
                    two='p(),p()' in sh(h['pm']); n+=1
                    o.write(json.dumps({'id':('two ' if two else 'one ')+f[:-9]+' '+h['id'],'md':'','doc':h['pm']})+'\n')
print(n)
