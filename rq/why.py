import re,collections
A=re.compile(r'\x1b\[[0-9;]*[A-Za-z]')
L=[A.sub('',l) for l in open('pod.log',errors='replace').read().split('\n')]
idx=[(i,re.match(r'(FAIL|TIMEOUT): (//\S+)',l)) for i,l in enumerate(L)]
idx=[(i,m[2]) for i,m in idx if m]; ends=[i for i,_ in idx[1:]]+[len(L)]
TIME=re.compile(r'gave up waiting|deadline exceeded|test timed out|took [\d.]+ s; cap|could not be made after|deadline|i/o timeout|timed? ?out',re.I)
for (i,t),e in zip(idx,ends):
    b=[x.strip() for x in L[i:e]]
    b=[x for x in b if 'pgmigrate' not in x and not re.match(r'\d{4}/\d\d/\d\d .*(INFO|WARN|DEBUG)',x) and not x.startswith('{')]
    fails=[x[9:] for x in b if x.startswith('--- FAIL')]
    time=[x for x in b if TIME.search(x)]
    want=[x for x in b if re.search(r'\w+\.go:\d+: ',x) and re.search(r'\bwant\b|\bgot\b|expected|does not|differs?|missing|no longer|left \d|refused|status \d{3}',x) and not TIME.search(x)]
    print('#',t.replace('//packages/envoy/','').replace('internal/dispatch/','').replace('dispatch_twobuild_release_one_','R1_')[:95],'| fails',len(fails),'| time',len(time),'| other',len(want))
    for x in time[:1]: print('    T',re.sub(r'^\S+go:\d+: ','',x)[:190])
    for x in want[:3]: print('    W',x[:300])
