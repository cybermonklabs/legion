# reasons.sh <log>: each failed top-level test with the kind of its failure: what it printed last, and whether its binary was near its limit
cp $1 rs.log; python3 -I - <<'P'
import re
L=open('/legion/scratch/tmp/talks/rs.log',errors='replace').read().split('\n')
seen=set()
for i,l in enumerate(L):
    m=re.match(r'.?--- FAIL: (Test\S+) \(([\d.]+)s\)',l)
    if not m or m.group(1) in seen: continue
    seen.add(m.group(1))
    block=[]
    for j in range(i+1,min(i+400,len(L))):
        if re.match(r'.?(--- |=== RUN|FAIL|ok|=+ Test output|PASS)',L[j]) : break
        block.append(L[j])
    for j in range(max(0,i-60),i): block.append(L[j])
    t='\n'.join(block)
    time=re.findall(r'(time limit[^\n]{0,80}|deadline exceeded|test timed out[^\n]{0,40}|gave up[^\n]{0,80}|case cap[^\n]{0,80}|NOT COMPLETE[^\n]{0,80}|took [\d.]+m?s[^\n]{0,60})',t)
    print(m.group(1),m.group(2)+'s','|',(time[0] if time else 'NO SIGN OF A TIME LIMIT')[:130])
P
