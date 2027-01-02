import re,sys
A=re.compile(r'\x1b\[[0-9;]*[A-Za-z]|\x16')
L=[A.sub('',l) for l in open('pod.log',errors='replace').read().split('\n')]
idx=[(i,re.match(r'(FAIL|TIMEOUT): (//\S+)',l)) for i,l in enumerate(L)]
idx=[(i,m[2]) for i,m in idx if m]; ends=[i for i,_ in idx[1:]]+[len(L)]
for (i,t),e in zip(idx,ends):
    if t.endswith(sys.argv[1]): open(sys.argv[1]+'.txt','w').write('\n'.join(L[i:e])); print(t,e-i)
