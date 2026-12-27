#!/usr/bin/env bash
# stage45.sh <full head sha> <base sha>: from a clean checkout of that head writes the 31 controls and the plan of v45, splits the plan in three and uploads every input with curl, as the pod's own identity.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2; J=$N/jobs; S=${H:0:8}; B=infra/INFRA-9586/tester-$S
[ "$(git -C $N/clone rev-parse HEAD)" = "$H" ] && [ -z "$(git -C $N/clone status --short)" ] || { echo "the clone is not a clean $H"; exit 2; }
rm -rf $N/mut-$S; python3 $N/mk45.py $N/clone/packages/envoy $N/mut-$S; mkdir -p $J/$S
python3 $N/mkplan45.py $N/clone $BASE $J/$S/plan45.json > $J/plan-$S.txt; grep -vE '^same' $J/plan-$S.txt; grep -q 'NOT FOUND \[\]' $J/plan-$S.txt; grep -q 'v45 numbers covered True' $J/plan-$S.txt
tar czf $J/$S/mut45.tar.gz -C $N/mut-$S .; [ "$(tar tzf $J/$S/mut45.tar.gz | grep -c '/files.json$')" = "$(ls $N/mut-$S | wc -l)" ]
python3 - $J/$S "${3:-none}" <<'PY'
import json,sys
d=sys.argv[1]; carried=set(sys.argv[2].split(',')); p=json.load(open(d+'/plan45.json'))
pos=[x for x in p['positive'] if x['label'] not in carried]; ctl=[x for x in p['controls'] if x['label'] not in carried]
cd=[c for c in ctl if c['pkg']=='cmd/dispatch']; rest=[c for c in ctl if c['pkg']!='cmd/dispatch']
for n,a,b in (('pos',pos,[]),('ctl-cmd',[],cd),('ctl-rest',[],rest)): json.dump(dict(p,positive=a,controls=b),open(f'{d}/plan-{n}.json','w'),indent=1); print(n,[x['label'] for x in a],len(b),'controls')
PY
A=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
put() { local g; g=$(curl -sSf -m 60 -X POST -H @<(printf 'Authorization: Bearer %s' "$A") -H 'Content-Type: application/octet-stream' --data-binary @"$1" "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=$(jq -rn --arg n "in/$2" '$n|@uri')" | jq -r .generation); [[ $g =~ ^[0-9]+$ ]] || return 1; echo "$2#$g@$(sha256sum "$1" | cut -d' ' -f1)"; }
R=$(put $J/order45.py $B/order45.py); M=$(put $J/$S/mut45.tar.gz $B/mut45.tar.gz)
for n in pos ctl-cmd ctl-rest; do L=$(put $J/$S/plan-$n.json $B/plan-$n.json); printf '%s %s %s\n' "$R" "$L" "$M" > $J/$S/inputs-$n; done
touch $J/$S/READY; echo STAGED
