import sys,os,re
import xml.etree.ElementTree as ET
root,names=sys.argv[1],[l.strip() for l in open(sys.argv[2]) if l.strip()]
for d,_,fs in os.walk(root):
    for f in fs:
        p=os.path.join(d,f)
        if f=='test.xml':
            n=dict(passed=0,skipped=0,failed=0)
            for c in ET.parse(p).getroot().iter('testcase'):
                if '/' in c.get('name',''): continue
                k='failed' if c.find('failure') is not None or c.find('error') is not None else 'skipped' if c.find('skipped') is not None else 'passed'
                n[k]+=1
                if k!='passed': print(k,c.get('name'))
            print(p[len(root):],n)
tot=0;rel={};bad=[]
rx=re.compile(r'\b('+'|'.join(names)+r')\b')
for d,_,fs in os.walk(root):
    for f in fs:
        for l in open(os.path.join(d,f),errors='replace'):
            if '42P01' in l or 'does not exist' in l and 'relation' in l:
                tot+=1
                for r in re.findall(r'relation \\*"([^"\\]+)',l) or ['?']: rel[r]=rel.get(r,0)+1
                if rx.search(l): bad.append(l[:300])
print('lines',tot,rel,'naming the eleven:',len(bad)); print('\n'.join(bad[:5]))
