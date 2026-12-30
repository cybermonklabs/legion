# allbuilds.sh OUT: refits, compiles and plays every build against the cases, and says what no case finds.
cd /legion/scratch/tmp/core62/topics; python3 builds.py && bash compile-builds.sh /legion/scratch/tmp/core62/topics/builds-all.json 2>&1 | tail -6 | cut -c1-200 && rm -f $1 && python3 playbuilds.py cases /legion/scratch/tmp/core62/topics/$1; python3 - $1 <<'P'
import json,sys
O='/legion/scratch/tmp/core62/topics/'
C={x['id']:x['case'] for x in json.load(open(O+'builds-all.json'))}
r=[json.loads(l) for l in open(O+sys.argv[1])]
s=[x for x in r if x['id'] and not x['fails'] and not x['panic'] and x['exit']==0]
print(len(r)-1,'played of',len(C),';',len(s),'not found by a case:')
for x in s: print('  ',x['id'],'|',C.get(x['id']))
print('odd exits:',[(x['id'],x['exit'],x['s']) for x in r if x['exit'] not in (0,1,2)],'the unbroken one:',r[0])
P
