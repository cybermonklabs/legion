
import os,re,subprocess
R='/legion/scratch/tmp/r8402/'
def names():
    return sorted({f for d in ('rw','d1/docs') for f in os.listdir(R+d) if f.endswith('.go')})
def at(f):
    for d in ('rw/','d1/docs/'):
        if os.path.exists(R+d+f): return R+d+f
    raise FileNotFoundError(f)
def src(f):
    with open(at(f)) as h: return h.read()
def save(f,t):
    with open(R+'rw/'+f,'w') as h: h.write(t)
def edited(t,pairs,name):
    for old,new in pairs:
        n=t.count(old)
        if n!=1: raise SystemExit(f'{name}: {n} times: {old[:90]!r}')
        t=t.replace(old,new)
    return t
def sub(f,*pairs): save(f,edited(src(f),pairs,f))
def ed(p,*pairs):
    with open(R+p) as h: t=h.read()
    t=edited(t,pairs,p)
    with open(R+p,'w') as h: h.write(t)
def show(f,a,b):
    for i,l in enumerate(src(f).split('\n')[a-1:b],a): print(f'{i}:{l}')
def find(rx,tests=False,width=160):
    r=re.compile(rx)
    for f in names():
        if f.endswith('_test.go') and not tests: continue
        with open(at(f)) as h:
            for i,l in enumerate(h,1):
                if r.search(l): print(f'{f}:{i}: {l.strip()[:width]}')
def func(name,cut=2500):
    r=re.compile(r'^(?://[^\n]*\n)*func (?:\([^)]*\) )?'+name+r'[\[(].*?^}',re.S|re.M)
    for f in names():
        m=r.search(src(f))
        if m: print('//',f); print(m.group(0)[:cut])
