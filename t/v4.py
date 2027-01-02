import re,sys
D='/legion/scratch/tmp/fd-tester7/w/'
for n in sys.argv[1:]:
    t='';s=set();k=0
    print('=====',n)
    for l in open(D+n+'.pod',errors='replace'):
        l=l.replace('\x16','').rstrip('\n')
        m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
        if m: t=m[1].replace('TestZZTester','')
        x=None
        if re.match(r'//\S+\s+(PASSED|FAILED|TIMEOUT|NO STATUS)',l) or re.match(r'\s*--- (PASS|FAIL)',l) or l.startswith('panic:') or 'cap row' in l: x=re.sub(r'\s+',' ',l)[:220]
        elif re.search(r'zz_tester_\w+_test\.go:\d+: ',l):
            b=re.sub(r'^.*?zz_tester_','',l)
            if 'dropping a retired' in b or 'dropped a retired' in b or 'requests, longest' in b or 'removed ' in b or 'current build: {"time"' in b: continue
            b=re.sub(r'"time":"[^"]*",','',b)
            x=t[:60].split('/')[0][:14]+'/'+t.split('/')[-1][:16]+' | '+b[:int(480)]
        if x and x not in s:
            s.add(x);k+=1
            if k<=400: print(x)
