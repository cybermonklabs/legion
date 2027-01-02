# usage: numbers.py <log>   the figures of each case: waits, doubles, copies, budgets, deadlocks
import re,sys,collections
case=None; out=collections.OrderedDict()
tags=re.compile(r'_test\.go:\d+: ((?:[A-Z]{3,}|\d+ of|load|hour|minute|copy|both|the copy|production)\b.*)')
skip=re.compile(r'^(STATE|WOKEN|LEASE|SENT|ERRORCODE|CROSS [a-zA-Z]|FROZEN sessions.*waited (?:[0-9.]+m?s).*)')
for l in open(sys.argv[1],errors='replace'):
    if l.startswith('=== CASE'): case=l.strip()[9:]; out[case]=[]; continue
    if case is None: continue
    m=tags.search(l)
    if m and not skip.match(m.group(1)) and not m.group(1).startswith('DEADLOCKS'): out[case].append(m.group(1).strip()[:330])
for c,v in out.items():
    if 'variant=[]' not in c: continue
    print('##',c)
    k=collections.Counter(re.sub(r'\d+(\.\d+)?','#',x) for x in v); seen=collections.Counter()
    for x in v:
        s=re.sub(r'\d+(\.\d+)?','#',x); seen[s]+=1
        if seen[s]<=4: print('  ',x)
        elif seen[s]==5: print(f'   ... {k[s]-4} more like it')
