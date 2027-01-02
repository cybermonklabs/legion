import sys,re
s=open(sys.argv[1],errors='replace').read()
L=s.split('\n'); seen={}; top=set()
for i,l in enumerate(L):
    m=re.search(r'--- FAIL: (\S+)',l)
    if not m: continue
    n=m.group(1)
    if n in seen: continue
    nxt=[x.strip()[:int(sys.argv[2]) if len(sys.argv)>2 else 200] for x in L[i+1:i+3] if x.strip() and '--- ' not in x]
    seen[n]=nxt
    top.add(n.split('/')[0])
for n,x in sorted(seen.items()):
    if any(k.startswith(n+'/') for k in seen): continue
    print('*',n[:110]); [print('    ',y) for y in x[:1]]
print(len(top),'tests'); print(re.findall(r'\[[\d,]+ / [\d,]+\] \d+ / \d+ tests[^;]*',s)[-1:])
