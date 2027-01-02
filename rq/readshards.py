import sys,glob,re,collections,json,os
d=sys.argv[1]; names=('TestTextsThat','TestADecisionBlockThePrevious')
n=collections.Counter(); mine=[]; skips=collections.Counter()
for f in sorted(glob.glob(d+'/**/test.log',recursive=True)):
    shard=(re.search(r'shard_(\d+)_of',f) or ['','0'])[1]
    for l in open(f,errors='replace'):
        m=re.search(r'--- (PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)',l)
        if not m: continue
        n[m.group(1)]+=1
        if m.group(1)=='SKIP': skips[m.group(2)]+=1
        if m.group(2).startswith(names): mine.append((shard,)+m.groups())
print(dict(n)); print(*mine,sep='\n'); print('skips',dict(skips))
w=collections.Counter()
for f in glob.glob(d+'/**/postgres-*.log',recursive=True):
    for l in open(f,errors='replace'):
        m=re.search(r'WARNING:\s+(\d+ texts waited in the queues.*)',l)
        if m: w[m.group(1).strip()]+=1
for k,v in w.most_common(): print(v,k)
if not n:
    f=sorted(glob.glob(d+'/**/test.log',recursive=True))[0]; print(f); print(open(f,errors='replace').read()[:1500])
    x=sorted(glob.glob(d+'/**/go-cases.jsonl',recursive=True))[:1]; print(x)
