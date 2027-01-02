import re,sys
L=[re.sub(r'^\S+Z ','',x) for x in re.sub(r'\x1b\[[0-9;]*m|\x16','',open(sys.argv[1],errors='replace').read()).split('\n')]
bad={}
for i,x in enumerate(L):
    m=re.search(r'--- FAIL: (\S+) \(',x)
    if m: bad[m.group(1)]=i
cur=None; own={b:[] for b in bad}; total=0
for i,x in enumerate(L):
    m=re.match(r'\s*=== [A-Z]+\s+(\S+)',x) or re.match(r'\s*--- [A-Z]+: (\S+)',x)
    if m: cur=m.group(1); total+=1; continue
    if 'Test output for //' in x: cur=None
    if cur in own: own[cur].append((i,x))
print('markers',total)
quiet=re.compile(r'evidence |phase=|log server|level=|NATS client lines|storetest: |Run with|dispatch log|write oracle|^\s*$')
for b in own:
    print('#',b,len(own[b]))
    keep=[(i,x) for i,x in own[b] if re.search(r'\.go:\d+: ',x) and not quiet.search(x)]
    for i,x in keep[-7:]: print('   ',i,x.strip()[:700])
