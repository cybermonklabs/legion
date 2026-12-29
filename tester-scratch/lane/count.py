"""count.py <8 digits> <list> [label passed on GitHub]...: which labels of a list a part of that head holds, and which have their PASSED line there."""
import collections,glob,os,re,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); S,F=sys.argv[1:3]; E=f'{W}/lane/{S}/'; rl=lambda f:{l.split()[0] for l in open(f) if l.startswith('//')}
c=lambda f:re.sub('\x1b\\[[0-9;]*[A-Za-z]','',open(f,errors='replace').read().replace('\r','\n')); gh=set(sys.argv[3:]); b=rl(F); mine=set().union(*[rl(f) for f in glob.glob(E+'parts/*.txt') if os.path.exists(f.replace('/parts/','/logs/').replace('.txt','.launch'))]); p={m[1] for f in glob.glob(E+'logs/*.log') for m in re.finditer(r'^(//\S+)\s+(?:\(cached\) )?PASSED',c(f),re.M)}|gh
print(len(b),'in a part',len(b&(mine|gh)),'in none',sorted(b-mine-gh)); print('passed',len(b&p),'open',len(b-p),dict(collections.Counter(q[:-4] for q in map(os.path.basename,sorted(glob.glob(E+'parts/*.txt'))) for x in rl(E+'parts/'+q)&(b-p))))
