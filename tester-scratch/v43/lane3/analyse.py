#!/usr/bin/env python3
"""analyse.py <lane3 log>: for each load and commit, the time of 200 and of 50 events, its share outside the stream's answers, and the paired differences to main with an exact sign-flip test."""
import re,sys,statistics as st,itertools,collections
wait,d={},{}
for l in open(sys.argv[1],errors='replace'):
    if m:=re.match(r'RUN (\w+) (\w+) round=(\d+) exit=(\d+) disk_wait_machine_ms=(\d+) disk_wait_container_ms=(\d+)',l):
        wait[(m[1],m[3],m[2])]=int(m[5])/1000
        if m[4]!='0': print('FAILED RUN',l.strip())
    if m:=re.match(r'LANE (\w+) (\w+) round=(\d+) events=(\d+) (.*)',l):
        d[(m[1],m[3],m[2],int(m[4]))]={k:float(v) for k,v in re.findall(r'(\w+)=([\d.]+)',m[5])}
def p(x):
    s=abs(sum(x)); return sum(abs(sum(a*b for a,b in zip(x,y)))>=s-1e-9 for y in itertools.product((1,-1),repeat=len(x)))/2**len(x)
C=('main','aced53b6','head')
for load in ('quiet','cpu','disk'):
    rs=sorted({r for k,r,_,_ in d if k==load},key=int)
    for ev in (50,200):
        for c in C:
            v=[d[(load,r,c,ev)] for r in rs if (load,r,c,ev) in d]
            if v: t=[x['T_ms']/1000 for x in v]; print(f"{load:5} {ev:3} {c:8} n={len(v)} T s median {st.median(t):.2f} best {min(t):.2f} worst {max(t):.2f} | outside answers ms {min(x['between_ms'] for x in v):.0f} to {max(x['between_ms'] for x in v):.0f} | slowest answer ms {max(x['slowest_answer_ms'] for x in v):.0f} | outstanding {max(x['outstanding'] for x in v):.0f}"+(f" | disk wait s median {st.median(wait[(load,r,c)] for r in rs if (load,r,c) in wait):.1f}" if ev==200 else ''))
for ev in (50,200):
    for a in ('head','aced53b6'):
        for loads in (('disk',),('quiet','cpu','disk')):
            x=[(d[(k,r,a,ev)]['T_ms']-d[(k,r,'main',ev)]['T_ms'])/1000 for k,r in sorted({(k,r) for k,r,_,_ in d if k in loads}) if (k,r,a,ev) in d and (k,r,'main',ev) in d]
            if x: print(f"{a} minus main, {ev} events, {'+'.join(loads)}: {sum(i>0 for i in x)} of {len(x)} rounds slower, median {st.median(x):+.2f} s, p={p(x):.2f}")
pts=[(wait[(k,r,c)],d[(k,r,c,200)]['T_ms']/1000+d[(k,r,c,50)]['T_ms']/1000,c) for k,r,c in wait if (k,r,c,200) in d and (k,r,c,50) in d]
if len(pts)>3:
    xs,ys=[a for a,_,_ in pts],[b for _,b,_ in pts]; mx,my=st.mean(xs),st.mean(ys); b=sum((x-mx)*(y-my) for x,y in zip(xs,ys))/sum((x-mx)**2 for x in xs); a=my-b*mx
    print(f"time of both cases = {a:.1f} s + {b:.2f} x the machine's disk wait, r={st.correlation(xs,ys):.2f}, n={len(pts)}; left over by commit: "+', '.join(f"{c} {st.mean(y-a-b*x for x,y,q in pts if q==c):+.2f} s" for c in C))
