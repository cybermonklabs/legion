import re,sys
D='/legion/scratch/tmp/fd-tester7/'
for n in sys.argv[1:]:
    t='';s=set();k=0
    print('=====',n)
    for l in open(D+n+'.log',errors='replace'):
        l=l.replace('\x16','').rstrip('\n')
        m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
        if m: t=m[1].replace('TestZZTester','')
        x=None
        if re.match(r'//\S+\s+(PASSED|FAILED|TIMEOUT|NO STATUS)',l) or re.match(r'\s*--- (PASS|FAIL)',l): x=re.sub(r'\s+',' ',l)[:200]
        elif re.search(r'zz_tester_\w+_test\.go:\d+: ',l):
            b=re.sub(r'^.*?zz_tester_','',l)
            if re.search(r'READ |holds |ERROR|gave up|want |no comment|lists no|database error|unanswered|did not answer|move|does not exist|REFUSED|stand',b) and 'file belongs' not in b and 'requests, longest' not in b: x=t[:50]+' | '+b[:430]
        elif re.match(r'panic:',l): x=l[:300]
        if x and x not in s:
            s.add(x);k+=1
            if k<=60: print(x)
    print('lines',k)
