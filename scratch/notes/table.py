import re,sys,statistics as st
d={}
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'(with|without) (Benchmark\S+)\s+\d+\s+(\d+) ns/op\s+(\d+) B/op\s+(\d+) allocs',l)
    if m: d.setdefault(m[2],{}).setdefault(m[1],[]).append((int(m[3])/1e6,int(m[4])/1e6))
for k,v in d.items():
    a=[x[0] for x in v['without']];b=[x[0] for x in v['with']]
    am,bm=st.median(a),st.median(b)
    print(f"{k[9:]:68} {am:7.1f} -> {bm:7.1f} ms {100*(bm/am-1):+5.1f}%  (min {min(a):.1f} {min(b):.1f}) | {st.median(x[1] for x in v['without']):6.1f} -> {st.median(x[1] for x in v['with']):6.1f} MB n={len(a)}")
