import gzip,json,sys,collections,hashlib,difflib
def load(p):
    return {(r['target'],r['at']):r for r in map(json.loads,gzip.open(p,'rt'))}
a,b=load(sys.argv[2]),load(sys.argv[3]); kinds=collections.Counter(); bad=0; size=0; status=collections.Counter()
for k in b:
    if k not in a: continue
    x,y=a[k]['answer'],b[k]['answer']; size+=len(y); kinds[' '.join(b[k]['name'].split()[:2])]+=1; status[y[:3]]+=1
    if x!=y:
        bad+=1; i=next((i for i,(p,q) in enumerate(zip(x,y)) if p!=q),min(len(x),len(y)))
        if bad<=12: print('ZZDIFFERENT',sys.argv[1],b[k]['name'],k[1],'at byte',i,'|',repr(x[max(0,i-120):i+80]),'|',repr(y[max(0,i-120):i+80]))
print('ZZCOMPARE',sys.argv[1],sum(kinds.values()),'pairs',size//10**6,'MB',dict(kinds),'statuses',dict(status),'missing',len(set(b)-set(a)),'different',bad)
