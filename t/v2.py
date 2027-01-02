import re
D='/legion/scratch/tmp/fd-tester7/'
t='';s=set()
print('== ev22 events, all other lines')
k=0
for l in open(D+'ev22.log',errors='replace'):
    l=l.replace('\x16','').rstrip('\n')
    m=re.match(r'=== (?:RUN|NAME)\s+(\S+)',l)
    if m: t=m[1]
    if 'GitHubEvents' in t and re.search(r'(events|floor_drops)_test\.go:\d+: ',l):
        b=re.sub(r'^.*?zz_tester_','',l)
        if 'READ' in b and 'lists' in b: continue
        y=re.sub(r'\d+','',b)[:200]
        if y in s: continue
        s.add(y);k+=1
        if k<=14: print(t[-17:],'|',b[:700])
print('== ct22 tail of conversation target')
ls=[l.replace('\x16','').rstrip('\n') for l in open(D+'ct22.log',errors='replace')]
for i,l in enumerate(ls):
    if 'PASS: TestZZTesterAConversationFileMovesInOneStep (' in l: print('\n'.join(x[:400] for x in ls[i:i+22]))
