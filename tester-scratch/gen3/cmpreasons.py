"""cmpreasons.py: for each control, the set of failing places and words (numbers taken out) at the join against eaad6933."""
import re,sys,os
J=os.path.dirname(os.path.abspath(__file__)); G=J+'/../gen3'
def load(d,x):
    o={}
    for k in ('bus','cmd','ob1','ob2','late','his1','his2'):
        f=f'{d}/logs/ctl-{k}{x}.log'; cur=None
        if not os.path.exists(f): continue
        for l in open(f,errors='replace'):
            if not l.startswith('tester: '): continue
            m=re.match(r'tester: (\S+) exit=(\d+)',l)
            if m: cur=o.setdefault(m[1],[m[2],set()]); continue
            m=re.search(r'(\w+_test\.go):\d+: (.*)',l)
            if m and cur: cur[1].add(m[1]+': '+re.sub(r'0x[0-9a-f]+|[\d.]+(ms|s)?|_INBOX\S+|Ab\w+','#',m[2])[:60])
    return o
a,b=load(G,'-h1'),load(J,'-j1'); same=diff=0
for k,v in b.items():
    if k.startswith('head-'): continue
    w=a.get(k)
    if w and w[0]==v[0] and (w[1]&v[1] or not w[1] and not v[1]): same+=1
    else: diff+=1; print('DIFFERS',k,'\n   was',w and (w[0],sorted(w[1])[:3]),'\n   is ',(v[0],sorted(v[1])[:3]))
print('same reason',same,'different',diff,'not there yet',len([k for k in a if k not in b]))
