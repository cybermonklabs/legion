import re,sys,collections
D='/legion/scratch/tmp/fd-tester7/w/'
for n in sys.argv[1:]:
    miss=collections.Counter(); req=0; lo=(0,''); ref=0; over=0; odd=[]; t=''; per=collections.Counter()
    seen=set()
    for l in open(D+n+'.txt',errors='replace'):
        m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
        if m: t=m[1].replace('TestZZTester','')
        if 'does not exist' in l:
            for x in re.findall(r'(relation|column|constraint|function|type) [\\"]*([\w.]+)[\\"]*[^"]{0,40}?does not exist',l): miss[x]+=1
        m=re.search(r'zz_tester_(\w+_test\.go:\d+): (.*)',l)
        if not m: continue
        key=(t,m[0])
        if key in seen: continue
        seen.add(key)
        r=re.search(r'(.*): (\d+) requests, longest ([\d.]+)(ms|s|µs)',m[2])
        if r:
            s=float(r[3])*{'ms':1e-3,'s':1,'µs':1e-6}[r[4]]; req+=int(r[2]); per[t]+=int(r[2])
            if s>lo[0]: lo=(s,t+' '+r[1])
        if 'REFUSED' in l: ref+=1
        if 'over 3s' in l: over+=1
    print(f'== {n}: {req} requests, longest {lo[0]:.3f} s ({lo[1]}), refused lines {ref}, over the bound {over}'); print('   missing',dict(miss)); print('   per case',dict(per))
