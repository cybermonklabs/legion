"""now.py <full head> <directory written by safe.py>: the parts in our architect's order: 00 the quick deciding tests, 01 and 02 the bus and every package that uses it directly, 03 to 10 the rest; the GitHub groups; order, slots, big."""
import collections,glob,json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); L=W+'/lane'; H,O=sys.argv[1:3]; S=H[:8]; D=f'{L}/{S}'; C=W+'/trial'
for x in('parts','logs'): os.makedirs(f'{D}/{x}',exist_ok=True)
rl=lambda f:[x.strip() for x in open(f) if x.strip()]; T=rl(O+'/tests.txt'); ts=set(T); al=set(rl(O+'/exclusive.txt')); times=json.load(open(L+'/times.json'))
new='//packages/envoy/internal/orbitimports:orbitimports_test'; ts.add(new); T=sorted(ts)
canary={'//tools/testservices/sandboxcanary:default_network_canary_test','//tools/testservices/sandboxcanary:sandboxcanary_test','//scripts:pane_environment_tmux_test'}
gh=(set(rl(O+'/requires-docker.txt'))|set(rl(O+'/requires-userns.txt'))|canary)&ts
q=[x for x in T if x not in gh and (x in(new,'//:gazelle_test','//packages/daemon/cmd/legiond:legiond_test','//bazel/go:module_proxy_test','//packages/envoy/internal/textcheck:textcheck_cipher_deps_test') or 'native_clock' in x or x.startswith(('//packages/envoy/internal/store:','//packages/envoy/internal/bus:')))]
g=lambda *a:subprocess.run(['git','-C',C,*a],capture_output=True,text=True).stdout
use={'//'+os.path.dirname(l.split(':',1)[1]) for l in g('grep','-lF','"//packages/envoy/internal/bus"',H,'--','*BUILD.bazel').split('\n') if l}
bus=[x for x in T if x not in gh and x not in q and x.split(':')[0] in use]; rest=[x for x in T if x not in gh and x not in q and x not in set(bus)]
def split(v,n):
    by=collections.defaultdict(list); [by[x.split(':')[0]].append(x) for x in v]; ch=[(p,xs[i:i+40]) for p,xs in by.items() for i in range(0,len(xs),40)]
    cost=lambda c:12+sum(times.get(x,6)*(4 if x in al else 1) for x in c[1]); b=[[0,[]] for _ in range(n)]
    for c in sorted(ch,key=lambda c:-cost(c)): m=min(b,key=lambda z:z[0]); m[0]+=cost(c); m[1]+=c[1]
    return b
for f in glob.glob(D+'/parts/*.txt'): os.remove(f)
P={'00':q}; info={}
for i,b in enumerate(split(bus,2)+split(rest,8),1): P[f'{i:02d}']=b[1]; info[f'{i:02d}']=round(b[0])
for p,v in P.items(): open(f'{D}/parts/{p}.txt','w').write('\n'.join(sorted(v))+'\n'); kb=(3500+3*sum(map(len,v))+69.1*len(v))/1000; assert kb<126,(p,kb)
a=[x for v in P.values() for x in v]; assert len(a)==len(set(a)) and set(a)|gh==ts and not set(a)&gh
open(D+'/parts/0v.txt','w').write('//packages/envoy:go_vet_linux\n'); open(D+'/order','w').write('\n'.join(['00','01','02','0v']+[f'{i:02d}' for i in range(3,11)])+'\n'); open(D+'/slots','w').write('12\n'); open(D+'/big','w').write('0v\n'); open(D+'/seen-red','w').close()
open(D+'/exclusive.txt','w').write(open(O+'/exclusive.txt').read()); G={'gh1':[x for x in gh if 'daemon/internal/agentsession' in x],'gh3':[x for x in gh if 'testdata/wrapped' in x or 'pi-legion' in x],'gh2':[x for x in gh if x in('//packages/dispatch:e2e_chromium_bus','//packages/dispatch:e2e_embedder','//scripts:dispatch_compose_credential_live_test','//packages/envoy/natslayout:natslayout_conforacle_test')]}
s={x for v in G.values() for x in v}; G['gh4']=[x for x in gh if x not in s]
for k,v in G.items(): open(f'{D}/{k}.lst','w').write(' '.join(sorted(v)))
print('parts',{p:len(v) for p,v in P.items()},'cost',info,'GitHub',{k:len(v) for k,v in G.items()},'in all',len(a)+len(gh)); print('packages that use the bus',len(use))
