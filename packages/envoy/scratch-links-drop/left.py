import re,sys,glob,collections
W='/legion/scratch/tmp/links-drop/work/'; B='packages/envoy/internal/dispatch/'
ch=set(open('changed-since127.names').read().split()); m=set(open('m.sorted').read().split())
where={}
for p in ('docs','refs','store','graphcensus','graphstore','pmdoc'):
    for f in glob.glob(W+B+p+'/*_test.go'):
        for t in re.findall(r'^func (Test\w+)\(',open(f).read(),re.M): where[p,t]=f[len(W):]
out=[]
for l in open('fails127.bypkg'):
    a=l.split()
    if len(a)<2 or a[0] not in ('docs','refs','store','graphcensus','graphstore','pmdoc'): continue
    f=where.get((a[0],a[1]))
    k='GONE' if not f else 'CHANGED' if f in ch else 'MERGED' if f in m else 'LEFT'
    out.append((k,a[0],f.rsplit('/',1)[1] if f else '-',a[1]))
print(collections.Counter((k,p) for k,p,_,_ in out))
open('left127.txt','w').write('\n'.join(' '.join(o) for o in sorted(set(out))))
c=collections.Counter((p,f) for k,p,f,_ in set(out) if k=='LEFT')
print(' '.join(f'{p}/{f}({n})' for (p,f),n in sorted(c.items())))
