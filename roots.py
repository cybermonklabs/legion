import re,sys
L=[l.replace('\x16','') for l in open(sys.argv[1],errors='replace').read().split('\n')]
cur=None; res={}
for i,l in enumerate(L):
    m=re.match(r'=+ Test output for (//[^ ]+)',l)
    if m: cur=m.group(1).rstrip(':'); res.setdefault(cur,{'f':[],'c':set(),'r':set()})
    if not cur: continue
    m=re.match(r'\s*--- FAIL: (\S+ \S+)',l)
    if m: res[cur]['f'].append((i+1,m.group(1)))
    m=re.match(r'\s*testwait: (\S+?): this give-up is collateral.*?: (Test\S+), waiting (.*)',l)
    if m: res[cur]['c'].add(m.group(1).split('/')[0]); res[cur]['r'].add((m.group(2).rstrip(','),m.group(3)[:150]))
for k,v in res.items():
    f=[x for x in v['f'] if '/' not in x[1].split(' ')[0]]
    nc=[x for x in f if x[1].split(' ')[0] not in v['c']]
    print('##',k,'fails',len(f),'not collateral',nc[:12])
    for r in sorted(v['r']): print('    root',r)
