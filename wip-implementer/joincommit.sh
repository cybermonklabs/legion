#!/bin/bash
# usage: joincommit.sh <pushed member commit> [prefix]: starts the six Jobs of the join at it; names that the tree does not hold are left out
cd "$(dirname "$0")"; C=$1 p=${2:-m}; echo $C > heads.join
git -C neworders fetch -q origin $C 2>/dev/null; python3 -I - $C $p <<'P'
import subprocess,re,sys
c,p=sys.argv[1:]; H=open('heads.head').read().strip()
q=lambda x:set(re.findall(r'"([a-zA-Z0-9_]+)"',subprocess.run(['git','-C','neworders','show',x+':packages/envoy/cmd/dispatch/BUILD.bazel'],capture_output=True,text=True).stdout))
h,j=q(H),q(c); assert j,'no BUILD file read'
new=sorted(x for x in j-h if re.fullmatch(r'dispatch_\w+_test',x)); gone=h-j
for g in ('j1','j2','j3','j4','j5'):
    L=[x for x in open(f'miss.{g}.txt').read().split() if not ('cmd/dispatch:' in x and x.split(':')[1] in gone)]
    L=[x for x in L if not ('cmd/dispatch:' in x and x.split(':')[1].startswith('dispatch_') and x.split(':')[1] not in h and x.split(':')[1] not in j and x.split(':')[1] in ('dispatch_process_mounts_test','dispatch_role_failure_rollback_test'))]
    if g=='j4': L+=['//packages/envoy/cmd/dispatch:'+x for x in new]
    open(f'miss.{p}{g}.txt','w').write('\n'.join(sorted(set(L)))+'\n'); print(p+g,len(set(L)))
print('new',new,'gone',sorted(x for x in gone if x.endswith('_test')))
P
setsid nohup ./one.sh $C ${p}ve --mem 24Gi --sh 'go -C packages/envoy build ./... && echo ENVOY-BUILT && go -C packages/envoy vet -tags testhooks ./... && go -C packages/envoy vet -tags "testhooks issuerls_previous" ./cmd/dispatch/ && echo ENVOY-OK' > /dev/null 2>&1 &
sleep 1; setsid nohup ./one.sh $C ${p}vd --mem 24Gi --sh 'go -C packages/daemon build ./... && echo DAEMON-BUILT && go -C packages/daemon vet -tags e2e ./... && echo DAEMON-OK' > /dev/null 2>&1 &
sleep 1; for g in j1 j2 j3 j4 j5; do setsid nohup ./one.sh $C $p$g $(sed 's/^/--bazel /' miss.$p$g.txt | tr '\n' ' ') --request-limits > /dev/null 2>&1 & sleep 1; done; date -u +%T
