# usage: resolve.py <out dir> <which> <base of inventory> <new of inventory> <mine>   settles the known conflicts of the inventory
import json,subprocess,sys,os
G='/legion/repos/github.com/cybermonklabs/legion/.git'; P='packages/envoy/internal/dispatch/doctext/'
out,conf,old,new,mine,paths=sys.argv[1],sys.argv[2],sys.argv[3],sys.argv[4],sys.argv[5],sys.argv[6:]
def show(c,p):
    r=subprocess.run(['git','--git-dir='+G,'show',f'{c}:{p}'],capture_output=True,text=True); return r.stdout if r.returncode==0 else None
for p in paths:
    os.makedirs(os.path.dirname(f'{out}/{p}'),exist_ok=True)
    o,n,m=(show(c,p) for c in (old,new,mine))
    if m is None: print('removed',p); continue
    if p.endswith('.json'):
        o,n,m=(json.loads(x) for x in (o,n,m)); r={}
        flat=lambda d:{(f,g,c) for f,v in d.items() for g,cs in v.items() for c in cs}
        res=(flat(m)|(flat(n)-flat(o)))-(flat(o)-flat(n))
        for f,g,c in sorted(res): r.setdefault(f,{}).setdefault(g,[]).append(c)
        text=json.dumps(r,indent='\t',ensure_ascii=False)+'\n'
    else:
        t=show(conf,p); text='\n'.join(l for l in t.split('\n') if not l.startswith(('<<<<<<< ','=======','>>>>>>> ')))
    open(f'{out}/{p}','w').write(text); print('settled',p)
