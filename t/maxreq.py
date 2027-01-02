import re
t='';best={}
for l in open('/legion/scratch/tmp/fd-tester7/ev22.log',errors='replace'):
    l=l.replace(chr(22),'')
    m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
    if m: t=m[1]
    r=re.search(r'(\w[\w -]*): (\d+) requests, longest ([\d.]+)(ms|s)\b',l)
    if r:
        s=float(r[3])*(1e-3 if r[4]=='ms' else 1)
        if s>best.get(t,(0,))[0]: best[t]=(s,r[1])
for k,v in best.items(): print(k,v)
