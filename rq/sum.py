import re
L=open('pod.log',errors='replace').read().split('\n')
ex=[l for l in L if re.search(r'Executed \d+ out of|tests? pass|INFO: Build completed',l)][-4:]
print('\n'.join(x[:200] for x in ex))
st={}
for l in L:
    m=re.match(r'(?:\x1b\[\S*?m)?(FAIL|TIMEOUT): (//\S+) \(',re.sub(r'\x1b\[[0-9;]*[A-Za-z]','',l))
    if m: st[m[2]]=m[1]
print(len(st),'failed targets/shards')
idx=[(i,re.match(r'(FAIL|TIMEOUT): (//\S+)',re.sub(r'\x1b\[[0-9;]*[A-Za-z]','',l))) for i,l in enumerate(L)]
idx=[(i,m[2]) for i,m in idx if m]
ends=[i for i,_ in idx[1:]]+[len(L)]
for (i,t),e in zip(idx,ends):
    b=[re.sub(r'\x1b\[[0-9;]*[A-Za-z]','',x) for x in L[i:e]]
    # stop at the end of this test's output
    for k,x in enumerate(b):
        if x.startswith('='*60) and k>5: b=b[:k]; break
    f=[x.strip() for x in b if re.match(r'\s*--- FAIL',x)]
    cap=[re.search(r'\["?(.*?)"?\] took ([\d.]+) s; cap',x) for x in b if 'took' in x and 'cap' in x]
    cap=[f'{c[1]} {float(c[2]):.0f}s' for c in cap if c]
    dl=sum(1 for x in b if re.search(r'gave up waiting|deadline exceeded|test timed out|TIMEOUT',x) and 'pgmigrate' not in x)
    print(t.replace('//packages/envoy/','').replace('internal/dispatch/',''),'| lines',len(b),'| FAIL',len(f),[x[9:80] for x in f[:3]],'| cap',cap[:4],'| deadline lines',dl)
