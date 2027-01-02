import sys,re,os,html,collections
n=int(os.environ.get('N','6')); W=int(os.environ.get('W','330'))
for p in sys.argv[1:]:
    import xml.etree.ElementTree as ET
    rows=[]
    for c in ET.parse(p).iter('testcase'):
        f=c.find('failure')
        if f is None: continue
        b=(f.text or '')+(f.get('message') or '')+''.join(x.text or '' for x in c.findall('system-out'))
        ls=[re.sub(r'\s*\n\s*',' ',x).strip() for x in re.findall('\x0f(.*?)(?:\x0e|$)',b.encode('utf8','replace').decode('utf8'),re.S)]
        ls=ls or [x.strip('\ufffd ') for x in b.split('\n') if re.match(r'\s*\ufffd\s*\w+\.go:\d+: ',x)]
        rows.append((c.get('name'),ls))
    print('##',p.replace('packages/envoy/internal/dispatch/','E/').replace('/test.xml',''),len(rows))
    c=collections.OrderedDict()
    for name,ls in rows:
        if not ls: c.setdefault(name.split('/')[0],[0,name,'(no line of its own)'])[0]+=1; continue
        l=ls[-1]; k=l.split(': ')[0]+re.sub(r'[0-9a-f-]{8,}|\d+','#',l)[:60]
        c.setdefault(k,[0,name,l]); c[k][0]+=1
    for k,v in list(c.items())[:n]: print('  ',v[0],v[1][:100],'\n        ',v[2][:W])
