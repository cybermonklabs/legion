import re,sys
A=re.compile(r'\x1b\[[0-9;]*[A-Za-z]|\x16')
L=[A.sub('',l) for l in open('pod.log',errors='replace').read().split('\n')]
idx=[(i,re.match(r'(FAIL|TIMEOUT): (//\S+)',l)) for i,l in enumerate(L)]
idx=[(i,m[2]) for i,m in idx if m]; ends=[i for i,_ in idx[1:]]+[len(L)]
for n in sys.argv[1:]:
    for (i,t),e in zip(idx,ends):
        if not t.endswith(n): continue
        b=L[i:e]; print('#####',t.split(':')[1], L[i][-60:])
        out=[]; seen=set()
        for k,x in enumerate(b):
            y=x.strip()
            if y.startswith('--- FAIL') or (re.search(r'gave up waiting|deadline exceeded|timed out|took [\d.]+ s; cap|panic:',y) and 'pgmigrate' not in y and not re.match(r'(time=|\d{4}/\d\d/\d\d )',y) and '=== RUN' not in y):
                z=y[:520]
                if re.sub(r'\d+','#',z)[:150] not in seen: seen.add(re.sub(r'\d+','#',z)[:150]); out.append(z)
        for z in out[:7]: print('  ',z)
