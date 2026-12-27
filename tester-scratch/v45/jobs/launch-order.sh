#!/usr/bin/env bash
# launch-order.sh <full head sha> <base sha>: checks the clone is that head, writes the controls and the plan from it, stages them and runs the Job.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2; J=$N/jobs; S=${H:0:8}
[ "$(git -C $N/clone rev-parse HEAD)" = "$H" ] && [ -z "$(git -C $N/clone status --short)" ] || { echo "the clone is not a clean $H"; exit 2; }
rm -rf $N/mut-$S; python3 $N/mk43.py $N/clone/packages/envoy $N/mut-$S; python3 $N/mkplan43.py $N/clone $BASE $J/plan41.json | tee $J/plan-$S.txt; grep -q 'NOT FOUND \[\]' $J/plan-$S.txt
tar czf $J/mut41.tar.gz -C $N/mut-$S .; A=()
for f in order41.py plan41.json mut41.tar.gz; do o=infra/INFRA-9586/tester-$S/$f; gcloud storage cp -q $J/$f gs://theorem-build-io/in/$o >/dev/null 2>&1; g=$(gcloud storage objects describe gs://theorem-build-io/in/$o --format='value(generation)'); A+=(--input "$f=$o#$g@$(sha256sum $J/$f | cut -d' ' -f1)"); done
mkdir -p $N/logs; "$LEGION_REMOTE_TEST" --ref "$H" "${A[@]}" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/order-proof --out $N/logs/order-$S.log --tail 200 --sh 'python3 "$RT_INPUTS/order41.py"'
