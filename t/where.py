import re,collections
D='/legion/scratch/tmp/fd-tester7/w/'
def rd(n):
    t=''
    for l in open(D+n+'.txt',errors='replace'):
        m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
        if m: t=m[1].replace('TestZZTester','')
        yield t,l.rstrip('\n')
for n in ('a21','b21'):
    c=collections.Counter(); ex={}
    for t,l in rd(n):
        if 'project_role_holder_marks' in l and 'does not exist' in l: c[t]+=1; ex.setdefault(t,l.strip()[:260])
    print('==',n); [print('  ',v,k) for k,v in c.items()]
    for k,v in list(ex.items())[:2]: print('   e.g.',v)
print('== n21 lines that are not a log line'); s=set(); k=0
for t,l in rd('n21'):
    if re.search(r'zz_tester_\w+_test\.go:\d+:',l) and '"severity"' not in l and 'requests, longest' not in l:
        x=(t+' | '+re.sub(r'^.*zz_tester_','',l))[:380]
        y=re.sub(r'\d+','',x)
        if y in s: continue
        s.add(y); k+=1
        if k<=26: print('  ',x)
print('== b21 running fill, test lines'); s=set(); k=0
for t,l in rd('b21'):
    if 'RunningKeyFill' in t and re.search(r'zz_tester_\w+_test\.go:\d+:',l) and '"severity"' not in l and 'requests, longest' not in l:
        x=(t.split('/')[-1][:60]+' | '+re.sub(r'^.*zz_tester_','',l))[:420]
        if x in s: continue
        s.add(x); k+=1
        if k<=40: print('  ',x)
