"""prep.py <full head> <list> <parts>: the parts for a head whose list is <list> (one label a line): 00 is the quick part (legiond_test and the weak tests), the rest balanced by the times measured so far; gh*.txt are the 25 that only GitHub can run. Uses the tag files of own-a504."""
import glob,json,os,re,subprocess,sys
W=open('/legion/scratch/tmp/infra9586-tester-current').read().strip(); L=W+'/lane'; H,F,N=sys.argv[1:4]; S=H[:8]; D=f'{L}/{S}'; os.makedirs(D+'/logs',exist_ok=True); os.makedirs(D+'/parts',exist_ok=True)
rl=lambda f:[x.strip() for x in open(f) if x.strip()]; O='/legion/scratch/tmp/own-a504/'; T=rl(F); assert len(T)==len(set(T))
times=json.load(open(L+'/times.json'))
for f in glob.glob(L+'/70242d50/logs/*.log')+glob.glob(L+'/a504ad61/logs/*.log'):
    for m in re.finditer(r'^(//\S+)\s+PASSED in ([0-9.]+)s',re.sub('[\x00-\x08\x0e-\x1f]','',open(f,errors='replace').read()),re.M): times[m[1]]=float(m[2])
json.dump(times,open(L+'/times.json','w'))
canary=['//tools/testservices/sandboxcanary:default_network_canary_test','//tools/testservices/sandboxcanary:sandboxcanary_test','//scripts:pane_environment_tmux_test']
quick=['//packages/daemon/cmd/legiond:legiond_test','//packages/envoy/cmd/intake-receiver:intake-receiver_test','//packages/envoy/infra/gcp:gcp_natslive_test','//packages/pi-envoy:bun_test_envoy','//packages/pi-envoy:bun_test_envoy_a_rows']
gh=set(rl(O+'requires-docker.txt'))|set(rl(O+'requires-userns.txt'))|set(canary); assert len(gh)==25 and gh<=set(T) and set(quick)<=set(T)
open(D+'/mix.txt','w').write('\n'.join(x for x in T if x not in gh and x not in quick)+'\n'); open(D+'/none.txt','w').close(); open(D+'/exclusive.txt','w').write(open(O+'exclusive.txt').read())
print(subprocess.run([sys.executable,L+'/split.py',D+'/mix.txt',H,N,D+'/none.txt',D+'/none.txt',D+'/none.txt',D+'/exclusive.txt'],capture_output=True,text=True).stdout[:700].replace("'",''))
open(D+'/parts/00.txt','w').write('\n'.join(quick)+'\n'); P=[os.path.basename(f)[:-4] for f in glob.glob(D+'/parts/*.txt')]
alone=set(rl(D+'/exclusive.txt')); parts={p:rl(f'{D}/parts/{p}.txt') for p in P}
open(D+'/order','w').write('\n'.join(['00']+sorted((p for p in P if p!='00'),key=lambda p:-sum(x in alone for x in parts[p])))+'\n'); open(D+'/slots','w').write('15\n'); open(D+'/big','w').close()
groups=[rl(L+'/70242d50/gh1.txt')[0].split(),rl(L+'/70242d50/gh2.txt')[0].split(),rl(L+'/70242d50/gh3.txt')[0].split()+canary,rl(L+'/70242d50/gh4.txt')[0].split()]
assert sorted(x for g in groups for x in g)==sorted(gh)
for i,g in enumerate(groups,1): open(f'{D}/gh{i}.txt','w').write(' '.join(g))
a=[x for v in parts.values() for x in v]; assert len(a)==len(set(a)) and set(a)|gh==set(T) and not set(a)&gh
print('list',len(T),'= parts',len(a),'+ GitHub',len(gh),'| order',open(D+'/order').read().split())
