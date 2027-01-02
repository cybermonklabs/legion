import sys,re
L=open(sys.argv[1],errors='replace').read().replace(chr(0x16),'').split('\n'); want=sys.argv[2:]
cur=None; seg={}
for l in L:
    m=re.match(r'=+ Test output for (//\S+?):?$',l)
    if m: cur=m.group(1); seg[cur]=[]; continue
    if re.match(r'=+$',l): cur=None
    if cur: seg[cur].append(l)
for k,v in seg.items():
    if want and not any(k.endswith(w) for w in want): continue
    F=[(i,x.strip()) for i,x in enumerate(v) if re.match(r'\s*--- FAIL',x)]
    print('##',k); 
    for i,x in F[:8]: print('  ',x[:200])
    P=[x.strip() for x in v if re.search(r'^panic|test timed out|gave up waiting|deadline exceeded',x)]
    for x in P[:4]: print('   !',x[:380])
    names=[x.split()[2].split('/')[0] for _,x in F]
    for n in dict.fromkeys(names):
        on=False; got=[]
        for x in v:
            m=re.match(r'\s*(?:=== (?:NAME|CONT|RUN|PAUSE)|--- \w+:)\s+(\S+)',x)
            if m: on=m.group(1).split('/')[0]==n
            elif on and re.search(r'_test\.go:\d+:',x) and not re.search(r'boot stages|answered /healthz',x): got.append(x.strip())
        for x in got[-5:]: print('   >',x[:380])
