"""fails.py <log>... : each failed Go test with the messages that stand under it."""
import re,sys
for path in sys.argv[1:]:
    t=open(path,'rb').read().decode('utf-8','replace').replace('\r','\n').split('\n'); print('########',path.rsplit('/',1)[-1],len(t),'lines')
    seen=set()
    for i,l in enumerate(t):
        m=re.match(r'(\s*)--- FAIL: (\S+)',l)
        if not m or m[2] in seen: continue
        seen.add(m[2]); print(l.strip()[:150]); n=0
        for k in t[i+1:i+400]:
            if re.match(r'\s*--- |^(FAIL|PASS|=== )',k): break
            if re.search(r'storetest:|level=|^\s*$|seeded|INFO|DEBUG',k): continue
            print('     ',k.strip()[:330]); n+=1
            if n>=5: break
    for l in dict.fromkeys(l for l in t if re.match(r'panic: |//\S+ .*(FAILED|TIMEOUT)|Executed \d',l)): print('  *',l[:200])
