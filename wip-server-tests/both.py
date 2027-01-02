"""both.py <head> <why>: the lines of each function left, which ask either address."""
import json,re,sys
d=json.load(open('/tmp/srv-10462/t.json')); D='packages/envoy/internal/dispatch/'
seen=set()
for why,fam,short,k,n in json.load(open(f'/tmp/srv-10462/kept.{sys.argv[1]}.json')):
    if why!=sys.argv[2] or (short,k) in seen: continue
    seen.add((short,k))
    for p in (D+'api/tests/'+short,D+short,short):
        if p in d: break
    t=d[p]; m=re.search(r'(?ms)^(?:func (?:\([^)]*\) )?|var |const |type )'+(re.escape(k))+r'\b.*?(?=^(?:func|var|const|type)\b|\Z)',t)
    print('##',fam,short,k)
    for l in (m[0] if m else '').split('\n'):
        if re.search(r'/api/v[12]/(?:events|search|(?:issues|artifacts)/.*events)',l): print('   ',l.strip()[:210])
