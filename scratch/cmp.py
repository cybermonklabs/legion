import re,sys
def load(p):
    t={};u={}
    for line in open(p,errors='replace'):
        g=re.match(r'^//packages/envoy/cmd/dispatch:(\S+)\s+.*?(PASSED|FAILED|TIMEOUT)(?: in)? ?(?:\d+ out of \d+ in )?([\d.]+)?s?',line)
        if g: t[g[1]]=(g[2],g[3])
        g=re.search(r'--- (PASS|FAIL): (Test[^ /]+) \(([\d.]+)s\)',line)
        if g: u.setdefault(g[2],(g[1],float(g[3])))
    return t,u
a=load(sys.argv[1]);b=load(sys.argv[2])
print('target | main | mine')
for k in sorted(set(a[0])|set(b[0])): print(k,a[0].get(k),b[0].get(k))
print('tests printed on both:')
for k in sorted(set(a[1])&set(b[1])): print(' ',k[:80],a[1][k],b[1][k])
