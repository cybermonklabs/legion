# maxholds.py <log>: the longest hold of the server for each row and size of batch, longest first within each size.
import re,sys,collections
def ms(t):
    return sum(float(v)*{'h':3.6e6,'m':6e4,'s':1e3,'ms':1,'µs':1e-3}[u] for v,u in re.findall(r'([\d.]+)(ms|µs|h|m|s)',t))
best=collections.defaultdict(list)
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'LOCK HOLD (\S+) run (\d+), (.*), in batches of (\d+), \d+: ([\d.a-zµ]+)',l)
    if m: best[(int(m[4]),m[1],m[3])].append((ms(m[5]),int(m[2])))
for size in sorted({k[0] for k in best},reverse=True):
    print('== batches of',size)
    for k,v in sorted(((k,v) for k,v in best.items() if k[0]==size),key=lambda x:-max(x[1])[0])[:14]:
        runs=sorted({r for _,r in v}); print(f"{max(v)[0]/1000:6.2f} s  {k[1]} {k[2][:110]}  runs: "+' '.join(f"{max(h for h,r in v if r==q)/1000:.2f}" for q in runs))
