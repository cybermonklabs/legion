#!/usr/bin/env bash
# stage-merged.sh <full head sha> <new merge base with main> <controls, comma separated> <changed tests pkg:Test,...>: in clone2, a clean checkout of the head: every case group of c-order and c-stream, the changed tests five times with -race, and the named controls. Uploads with curl as the pod's own identity.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2 CT=$3 CH=$4; J=$N/jobs; S=${H:0:8}; C=$N/clone2; B=infra/INFRA-9586/tester-$S
[ "$(git -C $C rev-parse HEAD)" = "$H" ] && [ -z "$(git -C $C status --short)" ] || { echo "clone2 is not a clean $H"; exit 2; }
rm -rf $N/mut-$S; python3 $N/mk45.py $C/packages/envoy $N/mut-$S; mkdir -p $J/$S
python3 $N/mkplan45.py $C $BASE $J/$S/plan45.json > $J/plan-$S.txt; grep -vE '^same' $J/plan-$S.txt; grep -q 'NOT FOUND \[\]' $J/plan-$S.txt
tar czf $J/$S/mut45.tar.gz -C $N/mut-$S .
python3 - $J/$S "$CT" "$CH" <<'PY'
import json,sys,collections
d,ct,ch=sys.argv[1:4]; p=json.load(open(d+'/plan45.json')); want=set(filter(None,ct.split(',')))
g=collections.defaultdict(list)
for x in filter(None,ch.split(',')): k,t=x.split(':'); g[k].append(t)
extra=[dict(label='pos-changed-'+k.replace('/','-'),pkg=k,roots=v,args=['-race','-timeout','900s','-count=10']) for k,v in g.items()]
S=['-timeout','200s']; own={'y1':['TestAnUpdateCarryingAllowBatchedTheServerLeavesUnansweredIsSentAgainUntilTheWaitEnds'],'y2':['TestAWindowsRunsWaitOnOneUnansweredStreamRead'],'y3':['TestAFastBatchWhoseServerFallsSilentAnswersNotAcknowledgedAfterItsWait'],'y4':['TestAFastBatchBesideAnotherOpenOneDoesNotStall'],'y5':['TestNoSessionAnswersForTheStreamOnDispatchsOutboxInbox']}
ctl=[c for c in p['controls'] if c['label'] in want]+[dict(label=k,mutant=k,pkg='natsgrant' if k=='y5' else 'internal/bus',roots=v,args=S) for k,v in own.items() if k in want]
import os
gap=[dict(x,label=x['label'].replace('pos-','gap-'),laid='z3') for x in p['positive'] if x['label'] in ('pos-outbox-order','pos-bus-window','pos-bus-stream','pos-cmd-dispatch','pos-natsgrant')]
if os.environ.get('POS'): p['positive']=[x for x in p['positive'] if x['label'] in os.environ['POS'].split(',')]
miss=want-{c['label'] for c in ctl}; assert not miss,miss
for n,a,b in (('pos',p['positive']+extra,[]),('ctl-rest',[],ctl),('gap',gap,[])): json.dump(dict(p,positive=a,controls=b),open(f'{d}/plan-{n}.json','w'),indent=1); print(n,[x['label'] for x in a],[x['label'] for x in b])
PY
A=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
put() { local g; g=$(curl -sSf -m 60 -X POST -H @<(printf 'Authorization: Bearer %s' "$A") -H 'Content-Type: application/octet-stream' --data-binary @"$1" "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=$(jq -rn --arg n "in/$2" '$n|@uri')" | jq -r .generation); [[ $g =~ ^[0-9]+$ ]] || return 1; echo "$2#$g@$(sha256sum "$1" | cut -d' ' -f1)"; }
R=$(put $J/order45.py $B/order45.py); M=$(put $J/$S/mut45.tar.gz $B/mut45.tar.gz)
for n in pos ctl-rest gap; do L=$(put $J/$S/plan-$n.json $B/plan-$n.json); printf '%s %s %s\n' "$R" "$L" "$M" > $J/$S/inputs-$n; done; touch $J/$S/READY; echo STAGED
