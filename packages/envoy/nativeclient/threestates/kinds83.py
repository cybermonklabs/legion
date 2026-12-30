# kinds83.py OUT: the stops of each part by kind, with the names of the known orders or the first seeds.
import re,sys,os,collections
d=sys.argv[1]
def load(n):
    p=f'{d}/{n}.log'
    return open(p,errors='replace').read() if os.path.exists(p) else ''
t=load('scripts'); kinds=collections.OrderedDict()
for part in re.split(r'(?m)^=== (?:NAME|CONT|RUN|PAUSE) +',t):
    name=part.split('\n',1)[0].split('/')[-1]
    for m in re.finditer(r'_test\.go:\d+: ([^\n]*?), in (\d+) of (\d+) plays',part): kinds.setdefault(m[1],[]).append(f'{name[:60]} ({m[2]}/{m[3]})')
print('== known orders, by kind'); [print(f'{len(v)}x {k}\n     '+'; '.join(v[:int(os.environ.get("MOST","14"))])) for k,v in kinds.items()]
for n in ('seeds','random','rare','short'):
    t=load(n); k=collections.OrderedDict(); total=0
    for m in re.finditer(r'^EACH ([^\n]*)\n(.*?)\nEND$',t,re.S|re.M):
        w=[None,None,m[1]] if 'WRONG' in m[2] else None; total+=1
        if not w: continue
        s=re.search(r'= seed (\d+)( [^\n]*)?',m[2]); k.setdefault(w[2],[]).append((s[1]+('w' if s[2] else '')) if s else '|'.join(re.findall(r'\d = ([^\n]*)',m[2]))[:170])
    if not t: continue
    print(f'== {n}: {total} orders shown'); [print(f'{len(v)}x {a}\n     '+' '.join(v[:9]) if n!='short' else f'{len(v)}x {a}\n     '+min(v,key=len)) for a,v in sorted(k.items(),key=lambda x:-len(x[1]))]
    if 'panic:' in t: i=t.index('panic:'); print(t[i:i+600])
