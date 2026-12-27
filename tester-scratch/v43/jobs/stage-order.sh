#!/usr/bin/env bash
# stage-order.sh <full head sha> <base sha>: writes the controls and the plan from a clean checkout of that head, splits the plan in three and stages every input. Prints one line per part for run-order.sh.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2; J=$N/jobs; S=${H:0:8}
[ "$(git -C $N/clone rev-parse HEAD)" = "$H" ] && [ -z "$(git -C $N/clone status --short)" ] || { echo "the clone is not a clean $H"; exit 2; }
rm -rf $N/mut-$S; python3 $N/mk43.py $N/clone/packages/envoy $N/mut-$S; python3 $N/mkplan43.py $N/clone $BASE $J/plan41.json > $J/plan-$S.txt; grep -E 'NOT FOUND|numbers' $J/plan-$S.txt; grep -q 'NOT FOUND \[\]' $J/plan-$S.txt
tar czf $J/mut41.tar.gz -C $N/mut-$S .; mkdir -p $J/$S
python3 - $J $S "${3:-none}" <<'PY'
import json,sys
j,s=sys.argv[1:3]; p=json.load(open(j+'/plan41.json')); carried=set(sys.argv[3].split(',')); p['positive']=[x for x in p['positive'] if x['label'] not in carried]; p['controls']=[x for x in p['controls'] if x['label'] not in carried]; cd=[c for c in p['controls'] if c['pkg']=='cmd/dispatch']; rest=[c for c in p['controls'] if c['pkg']!='cmd/dispatch']
for n,pos,ctl in (('pos',p['positive'],[]),('ctl-cmd',[],cd),('ctl-rest',[],rest)):
    json.dump(dict(p,positive=pos,controls=ctl),open(f'{j}/{s}/plan-{n}.json','w'),indent=1); print(n,len(pos),'groups',len(ctl),'controls')
PY
put() { gcloud storage cp -q $1 gs://theorem-build-io/in/$2 >/dev/null 2>&1; echo "$2#$(gcloud storage objects describe gs://theorem-build-io/in/$2 --format='value(generation)')@$(sha256sum $1 | cut -d' ' -f1)"; }
B=infra/INFRA-9586/tester-$S; R=$(put $J/order41.py $B/order41.py); M=$(put $J/mut41.tar.gz $B/mut41.tar.gz)
for n in pos ctl-cmd ctl-rest; do printf '%s %s %s\n' "$R" "$(put $J/$S/plan-$n.json $B/plan-$n.json)" "$M" > $J/$S/inputs-$n; done; echo STAGED
