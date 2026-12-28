#!/usr/bin/env python3
"""cmpfuncs.py <clone> <from> <to> <mutants dir>: for each control, the functions it edits and the tests it must fail that changed between two commits, and the functions of the send path that changed at all. A control carries only where both lists are empty."""
import functools,json,os,re,subprocess,sys
C,P,H,MUT=sys.argv[1:5]
g=lambda *a: subprocess.run(['git','-C',C,*a],capture_output=True,text=True).stdout
FN=re.compile(r'^func (?:\([^)]*\) )?(\w+)[^\n]*\{\n.*?^\}',re.M|re.S)
DIRS=['internal/dispatch/outbox','internal/bus','cmd/dispatch','natsgrant','internal/dispatch/duty']
import io,tarfile
FILES={}
def load(r):
    raw=subprocess.run(['git','-C',C,'archive','--format=tar',r,*[f'packages/envoy/{d}' for d in DIRS]],capture_output=True,check=True).stdout
    with tarfile.open(fileobj=io.BytesIO(raw)) as t: FILES[r]={m.name.replace('packages/envoy/','',1):t.extractfile(m).read().decode(errors='replace') for m in t.getmembers() if m.isfile() and m.name.endswith('.go')}
for r in {P,H}: load(r)
def src(r,p): return FILES[r][p] if p in FILES[r] else g('show',f'{r}:packages/envoy/{p}')
def code(s): return re.sub(r'^\s*//.*\n','',s,flags=re.M)
def funcs(s): return {m[1]:code(m[0]) for m in FN.finditer(s)}
allf={}
for r in (P,H):
    allf[r]={}
    for d in DIRS:
        for p in [x for x in FILES[r] if os.path.dirname(x)==d]:
            if p.endswith('.go'):
                for k,v in funcs(src(r,p)).items(): allf[r].setdefault((d,k,p.endswith('_test.go')),[]).append(v)
ch={k for k in set(allf[P])|set(allf[H]) if sorted(allf[P].get(k,[]))!=sorted(allf[H].get(k,[]))}
for d in DIRS:
    x=sorted(k for (q,k,t) in ch if q==d and not t); print(f'product functions changed in {d} ({len(x)}):',', '.join(x)[:1500])
plan={c['label']:c for f in ('ctl-rest','ctl-cmd') for c in json.load(open(f'jobs/7d289647/plan-{f}.json'))['controls']}
carry,run=[],{}
for l,c in plan.items():
    why=[]
    for t in c['roots']:
        if (c['pkg'],t,True) in ch: why.append('test '+t)
    for f in json.load(open(f'{MUT}/{l}/files.json'))['files']:
        new,old=funcs(open(f'{MUT}/{l}/{f}').read()),funcs(src(H if os.environ.get('MUTANTS_AT')!='from' else P,f))
        for k in new:
            if new[k]!=old.get(k) and (os.path.dirname(f),k,f.endswith('_test.go')) in ch: why.append('edits '+k)
    (run.__setitem__(l,why) if why else carry.append(l))
print('controls whose functions or tests changed:',json.dumps(run,indent=1)); print('unchanged by this measure:',' '.join(carry))
