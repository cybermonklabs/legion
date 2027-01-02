import re,glob,json,collections
s=open('rt-reach5.log',errors='replace').read().replace('\x16','')
R={m[1]:(m[2],m[3]) for m in re.finditer(r'^REACHED (//\S+) (\S+) (\S+)',s,re.M)}
man={l for l,v in R.items() if 'manual' in v[1].split(',')}
suites={l for l in R if any(k.startswith(l+'_shard_') for k in R)}
ci=json.load(open('reached.json')); cip={l for l,v in ci.items() if v[3]=='PASSED'}
print('ci results',collections.Counter(str(v[3]) for v in ci.values()))
new=('7d203419821c','acc0ebbf140d','0b02192d0e91','33211431a85f','a4f957bb0d65')
P=collections.defaultdict(set)
for f in glob.glob('rt-*.log'):
    c=open(f+'.client',errors='replace').read() if glob.glob(glob.escape(f)+'.client') else ''
    m=re.search(r'run (?:out/legion/)?\d{8}T\d{6}Z-([0-9a-f]{12})',c) or re.search(r' at ([0-9a-f]{12})',c)
    if not m: continue
    t=open(f,errors='replace').read().replace('\x16','')
    for x in re.finditer(r'^(//\S+)\s+(?:\(cached\) )?PASSED\b',t,re.M): P[x[1]].add(m[1])
on=set()
for f in glob.glob('miss.*.txt'):
    g=f[5:-4]
    if g in('slow','heap') or glob.glob(f'miss-*.log') and any(re.search(rf'\b{g} (sent|started)',open(k).read()) for k in glob.glob('miss-*.log')) or g in('ss1','ss2','zz1','zz2','reds','flag'): on|=set(open(f).read().split())
all_=set(R)-man-suites
head={l for l in P if P[l]&set(new)}
left=all_-cip-head-on
print('to cover',len(all_),'ci passed',len(all_&cip),'passed in my runs at the head or 7d20',len(all_&head-cip),'running',len((all_&on)-cip-head),'left',len(left))
old={l for l in left if P.get(l)}; print('left: ran only at older heads',len(old),'never',len(left-old)); print(collections.Counter(R[l][0] for l in left))
for p,n in collections.Counter(l.split(':')[0] for l in left).most_common(30): print(n,p)
print('never:',sorted(left-old)[:12]); json.dump(sorted(left),open('left.json','w'))
