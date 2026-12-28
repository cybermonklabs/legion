"""split.py <label file> <full head> <parts> <docker file> <userns file> <refused file> <exclusive file>: checks the list, takes out the labels tagged requires-docker or requires-userns and those Bazel refuses on x86 (not-run.txt, each with its reason; they count by a pass on GitHub at the head), and cuts the rest into parts/<nn>.txt, balanced by known test times. The three files come from bazel at the head; an empty one is a true answer, a missing one is refused."""
import collections,re,sys,os,subprocess
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); F,H,N=sys.argv[1],sys.argv[2],int(sys.argv[3]); L=f'{W}/lane/{H[:8]}'; os.makedirs(L+'/parts',exist_ok=True)
raw=[re.split(r'\s',x.strip())[0].strip('",') for x in open(F) if x.strip() and not x.lstrip().startswith('#')]
bad=[x for x in raw if not re.fullmatch(r'//[A-Za-z0-9_./+=,@~-]*:[A-Za-z0-9_./+=,@~-]+',x) or '...' in x]; labs=list(dict.fromkeys(raw)); print('labels',len(labs),'doubles',len(raw)-len(labs),'odd',bad[:5]); assert not bad
tagged=lambda f:{x.strip() for x in open(f) if x.strip()}
docker,userns,refused=(tagged(sys.argv[i]) for i in(4,5,6)); known={'//packages/dispatch:e2e_chromium_bus','//packages/dispatch:e2e_embedder'}&set(labs)
assert not known-userns,('known to need user namespaces, but not in the tag file',sorted(known-userns))
total=set(labs); why={x:'requires-userns' if x in userns else 'requires-docker' if x in docker else 'refused on x86' for x in labs if x in userns|docker|refused}; labs=[x for x in labs if x not in why]
for f in os.listdir(L+'/parts'): os.remove(f'{L}/parts/{f}')
open(L+'/not-run.txt','w').write(''.join(f'{x}\t{r}\n' for x,r in sorted(why.items(),key=lambda k:(k[1],k[0])))); print('not run',len(why),dict(collections.Counter(why.values())))
# a package stays together, so its code is built in one part; one with more than 40 labels is cut into runs of 40. A chunk costs its build and its tests' time over the CPUs.
import json
times=json.load(open(W+'/lane/times.json')); fam=lambda x:re.sub(r'(_shard)?_\d+$','',x); byfam=collections.defaultdict(list); alone=tagged(sys.argv[7]) # tagged exclusive: each runs by itself, so its whole time counts
for x,t in times.items(): byfam[fam(x)].append(t)
sec=lambda x:times.get(x) or (sorted(byfam[fam(x)])[len(byfam[fam(x)])//2] if byfam.get(fam(x)) else 8)
def build(p):
    if p.startswith('//packages/envoy/scripts'): return 240
    if p.startswith('//packages/dispatch') or p.startswith('//packages/proof-editor'): return 150
    if p.startswith(('//packages/envoy/cmd/','//packages/envoy/internal/dispatch/api','//packages/envoy/infra','//packages/daemon','//packages/envoy/loadtest')): return 120
    return 40 if p.startswith('//packages/envoy') else 15
units=collections.defaultdict(list)
for x in sorted(labs,key=lambda x:(x.split(':')[0],fam(x),[int(n) for n in re.findall(r'\d+$',x)] or [0])): units[x.split(':')[0]].append(x)
chunks=[(build(u)+sum(sec(x)*(1 if x in alone else .1) for x in v[i:i+40]),u,v[i:i+40]) for u,v in units.items() for i in range(0,len(v),40)]; chunks.sort(key=lambda c:(-c[0],c[1]))
parts=[[0,[]] for _ in range(N)]
for c in chunks: p=min(parts,key=lambda p:(p[0],len(p[1]))); p[0]+=c[0]; p[1]+=c[2]
print('packages',len(units),'chunks',len(chunks),'heaviest',[(round(c[0]),c[1],len(c[2])) for c in chunks[:6]])
seen=[x for p in parts for x in p[1]]; assert sorted(seen)==sorted(labs) and len(seen)==len(set(seen))
for i,p in enumerate(parts,1): open(f'{L}/parts/{i:02d}.txt','w').write('\n'.join(sorted(p[1]))+'\n')
assert set(seen)|set(why)==total and len(seen)+len(why)==len(total); print('accounted for',len(total),'=',len(seen),'+ not run',len(why))
print('parts',[len(p[1]) for p in parts],'cost',[round(p[0]) for p in parts],'alone in each',[sum(x in alone for x in p[1]) for p in parts],'packages in each',[len({x.split(':')[0] for x in p[1]}) for p in parts]); print(collections.Counter('/'.join(x.split(':')[0].split('/')[2:5]) for x in labs).most_common(14))
