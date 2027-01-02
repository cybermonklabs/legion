import re,sys
L=open(sys.argv[1],errors='replace').read().split('\n')
idx=[i for i,l in enumerate(L) if re.match(r'(FAIL|TIMEOUT): //',l)]
noise=re.compile(r'seeded rows|cloned from|built an index|test connection slots|INFO |evidence twobuild|^\s*\[[0-9,]+ /|PASS|=== |elapsed=|^\s*$|"level":"INFO"|level=INFO|^PASSED: |OpenTelemetry|sha256=')
for n,i in enumerate(idx):
    j=min(idx[n+1] if n+1<len(idx) else len(L), i+5000)
    end=next((k for k in range(i+1,j) if L[k].startswith('=====') and 'Test output' not in L[k]), j)
    print('#####',i,re.sub(r'//packages/envoy/','',L[i]).split(' (')[0], re.findall(r'shard \d+',L[i])[:1])
    b=L[i+1:end]
    f=[k for k,l in enumerate(b) if '--- FAIL' in l or 'panic:' in l]
    out=[]
    for k in f[:4]:
        for m in range(max(0,k-6),min(len(b),k+6)):
            if not noise.search(b[m]) and m not in [o[0] for o in out]: out.append((m,b[m]))
    if not f: out=[(m,l) for m,l in enumerate(b) if not noise.search(l)][-8:]
    for m,l in out[:16]: print('    ',l.strip()[:330])
