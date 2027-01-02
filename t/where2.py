import re
D='/legion/scratch/tmp/fd-tester7/w/'
def rd(n):
    t=''
    for l in open(D+n+'.txt',errors='replace'):
        m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
        if m: t=m[1].replace('TestZZTester','')
        yield t,l.rstrip('\n')
def show(n,pick,mx,w):
    s=set();k=0
    for t,l in rd(n):
        if re.search(r'zz_tester_\w+_test\.go:\d+:',l) and '"severity"' not in l and 'requests, longest' not in l and pick(t,l):
            x=(t.split('/',1)[-1][:70]+' | '+re.sub(r'^.*zz_tester_','',l))[:w]
            if x in s: continue
            s.add(x);k+=1
            if k<=mx: print('  ',x)
print('== n21: index lines'); show('n21',lambda t,l:'events_repo_project' in l,12,420)
print('== n21: killed'); show('n21',lambda t,l:'Killed' in t and 'removed' not in l,18,300)
print('== b21 running fill rest'); show('b21',lambda t,l:'RunningKeyFill' in t and ('everything' in t or 'control' in t or ('after_the_step' in t and ('ENDED' in l or 'WALKED' in l))) and 'removed' not in l and 'WENT' not in l,20,620)
print('== a21 keyfill'); show('a21',lambda t,l:'KeyFillOf' in t and 'removed' not in l,24,330)
