# usage: routes.py <clone> [files...]: prints /api/v2 literals that match no route of the document
import re,sys,json,os,glob
root=sys.argv[1]; d=root+'/packages/contracts/schemas/dispatch-openapi-v2/paths/'
from urllib.parse import unquote
routes={}
for f in os.listdir(d):
    if not f.endswith('.json'): continue
    p=json.load(open(d+f)); routes[unquote(f[:-5])]=p
rx=[(re.compile('^'+re.sub(r'\\\{[^}]*\\\}','[^/?]+',re.escape(r))+'$'),r,p) for r,p in routes.items()]
files=sys.argv[2:] or glob.glob(root+'/packages/daemon/**/*_test.go',recursive=True)
lit=re.compile(r'"(?:[^"\\]|\\.)*"')
M={'MethodGet':'get','MethodPost':'post','MethodPut':'put','MethodPatch':'patch','MethodDelete':'delete'}
for f in files:
    for n,line in enumerate(open(f),1):
        for m in re.finditer(r'"([^"]*?)(/api/v2/[^"]*)"((?:\s*\+\s*(?:"[^"]*"|[A-Za-z0-9_.]+(?:\([^()]*(?:\([^()]*\))?[^()]*\))?(?:\[[^\]]*\])?(?:\.[A-Za-z0-9_]+)*))*)',line):
            s=m.group(2)
            for part in re.findall(r'\+\s*("[^"]*"|[^+]+)',m.group(3)):
                part=part.strip(); s+= part[1:-1] if part.startswith('"') else 'X'
            s=re.sub(r'%[a-z]','X',s); q=s.split('?')
            path=q[0]; 
            hit=[(r,p) for x,r,p in rx if x.match(path)]
            # prefer literal
            meth=[M[x] for x in re.findall(r'http\.(Method\w+)',line) if x in M]+[x.lower() for x in re.findall(r'"(GET|POST|PUT|PATCH|DELETE)[ "]',line)]
            if not hit:
                print(f"{f.replace(root+'/','')}:{n}: NO ROUTE {meth} {s}")
                continue
            ms=set(k for r,p in hit for k in p)
            if meth and not set(meth)&ms: print(f"{f.replace(root+'/','')}:{n}: NO METHOD {meth} {s} has {sorted(ms)}")
            if len(q)>1:
                keys=set(k.split('=')[0] for k in '?'.join(q[1:]).split('&'))
                have=set()
                for r,p in hit:
                    for k,o in p.items():
                        if isinstance(o,dict):
                            for a in o.get('parameters',[]):
                                if '$ref' in a: have.add(a['$ref'].split('/')[-1])
                                else: have.add(a.get('name'))
                bad=[k for k in keys if k and k not in have]
                if bad: print(f"{f.replace(root+'/','')}:{n}: QUERY {bad} {s} has {sorted(map(str,have))}")
