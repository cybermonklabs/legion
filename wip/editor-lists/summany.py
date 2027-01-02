import sys,json,re,collections
c=collections.defaultdict(collections.Counter); best={}
L=sys.stdin.read().split('\n'); i=0
while i<len(L):
    m=re.match(r'(src\S*) (\{.*)',L[i])
    if m: c[m[1]].update(json.loads(m[2]))
    elif L[i].startswith('## '):
        k=L[i][3:].strip(); v=[x.strip() for x in L[i+1:i+4]]; i+=3
        if k not in best or len(v[0])<len(best[k][0]): best[k]=v
    i+=1
for n in c: print(n,dict(c[n]))
for k in sorted(best): print('\n##',k); print('\n'.join(best[k]))
