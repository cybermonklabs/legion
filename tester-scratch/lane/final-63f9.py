"""final.py: the last message's facts for #15475's cba315ef: each of the 2,831 labels against the merger's tests.txt, from each part's own log; every run id; every label that was red once, with the red run and the run that passed."""
import collections,glob,os,re,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); D=W+'/lane/63f960f3'; c=lambda f:re.sub('\x1b\\[[0-9;]*[A-Za-z]|[\x00-\x08\x0e-\x1f]','',open(f,errors='replace').read()); rl=lambda f:[x.strip() for x in open(f) if x.strip()]
T=set(rl('/legion/scratch/tmp/own-63f9/tests.txt')); gh=set(' '.join(open(f'{D}/gh{i}.lst').read() for i in(1,2,3,4,5) if os.path.exists(f'{D}/gh{i}.lst')).split()); need=T-gh; assert gh<=T
ok=collections.defaultdict(list); red=collections.defaultdict(list); runs=[]
for f in sorted(glob.glob(D+'/logs/*.launch')):
    p=os.path.basename(f)[:-7]; l=c(f); g=f'{D}/logs/{p}.log'; t=c(g) if os.path.exists(g) else ''; e=re.search(r'^exit (\d+) at (\S+)$',l,re.M); r=re.search(r'(\d{8}T\d{6}Z-63f960f30c2d-[0-9a-f]{4})',l+t); r=r[1] if r else '?'
    s={m[1]:(m[2],m[3].strip()) for m in re.finditer(r'^(//\S+)\s+(?:\(cached\) )?(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS|INCOMPLETE)\b([^\n]*)',t,re.M)}
    for x,(v,w) in s.items(): (ok if v=='PASSED' else red)[x].append((p,r,v+' '+w))
    u=re.search(r'usage: (\d+) s, mean ([\d.]+) cores',t); runs.append((p,r,e and e[1],e and e[2],len(rl(f'{D}/parts/{p}.txt')),sum(v=='PASSED' for v,_ in s.values()),u and round(int(u[1])/60,1),u and u[2],bool(re.search('8bb|gs://theorem-build-io/out/legion/'+re.escape(r),l+t))))
left=sorted(need-set(ok)); extra=sorted((set(ok)|set(red))-need)
print('need',len(need),'passed',len(need&set(ok)),'left',len(left),'not in the list',extra); [print('part',*x[:8]) for x in runs]; print('open',[x[0] for x in runs if x[2] is None],'not started',[p for p in rl(D+'/order') if not os.path.exists(f'{D}/logs/{p}.launch')])
for x,v in red.items(): print('RED',x,v,'PASS',ok.get(x))
if '--left' in sys.argv: print('\n'.join(left))
