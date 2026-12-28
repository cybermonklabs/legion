"""split.py <label file> <full head> <parts>: checks the list, cuts it into parts with the packages mixed, writes parts/<nn>.txt."""
import collections,re,sys,os,subprocess
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); F,H,N=sys.argv[1],sys.argv[2],int(sys.argv[3]); L=f'{W}/lane/{H[:8]}'; os.makedirs(L+'/parts',exist_ok=True)
raw=[re.split(r'\s',x.strip())[0].strip('",') for x in open(F) if x.strip() and not x.lstrip().startswith('#')]
bad=[x for x in raw if not re.fullmatch(r'//[A-Za-z0-9_./+=,@~-]*:[A-Za-z0-9_./+=,@~-]+',x) or '...' in x]; labs=list(dict.fromkeys(raw)); print('labels',len(labs),'doubles',len(raw)-len(labs),'odd',bad[:5]); assert not bad
github={'//packages/dispatch:e2e_chromium_bus','//packages/dispatch:e2e_embedder','//scripts:dispatch_compose_credential_live_test'}
print("may need GitHub's machines:",sorted(github&set(labs)))
# one unit is up to 12 labels of a package that share a name but for the shard, so a binary is linked in few parts
units=collections.defaultdict(list)
for x in labs: units[re.sub(r'(_shard)?_\d+$','',x)].append(x)
def w(u):
    p=u.split(':')[0]
    return 4 if p.startswith('//packages/envoy/scripts') or 'e2e' in u or 'browser' in u or 'multiprocess' in u else 3 if p.startswith(('//packages/envoy/cmd/','//packages/daemon','//packages/envoy/infra')) else 2 if p.startswith('//packages/envoy') else 1
chunks=[(w(u)*len(v[i:i+12]),u,v[i:i+12]) for u,v in units.items() for i in range(0,len(v),12)]; chunks.sort(key=lambda c:(-c[0],c[1]))
parts=[[0,[]] for _ in range(N)]
for c in chunks: p=min(parts,key=lambda p:(p[0],len(p[1]))); p[0]+=c[0]; p[1]+=c[2]
seen=[x for p in parts for x in p[1]]; assert sorted(seen)==sorted(labs) and len(seen)==len(set(seen))
for i,p in enumerate(parts,1): open(f'{L}/parts/{i:02d}.txt','w').write('\n'.join(sorted(p[1]))+'\n')
print('parts',[len(p[1]) for p in parts],'weights',[p[0] for p in parts]); print(collections.Counter('/'.join(x.split(':')[0].split('/')[2:5]) for x in labs).most_common(14))
