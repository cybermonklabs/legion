#!/usr/bin/env bash
# start-h2.sh packages|api|timed-one|timed-full
S=/legion/scratch/tmp/bc; H=$(cat $S/C3); k=$1; J=$S/jobs/h4-$k
F=$(base64 -w0 $S/jobfilter.py); R=$(gzip -9c $S/proof/h2.sh | base64 -w0); P=$(paste -sd'|' $S/proof/parts-tests.txt)
T=$(grep -vxFf $S/proof/parts-tests.txt $S/proof/api-tests.txt | paste -sd'|' | gzip -9c | base64 -w0)
tests="export FILTER=$F PARTS='$P'; export REACHED=\$(echo $T | base64 -d | gzip -d); echo $R | base64 -d | gzip -d > /tmp/h2.sh; bash /tmp/h2.sh $k"
timed() { echo "set -euo pipefail; grep -m1 'model name' /proc/cpuinfo; $1 mkdir -p /work/tmp/bc-evidence; cd packages/envoy; LOCK_HOLDS_COPIES=$2 LOCK_HOLDS_REPEAT=$3 go test -count=1 -tags testhooks -v -timeout $4 -run '^TestMeasureLockHolds\$' ./internal/dispatch/docs 2>&1 | tee /work/tmp/bc-evidence/output.log"; }
pg=(--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on)
t=(--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi "${pg[@]}")
case $k in
packages|all) a=(--cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 10800 --sh "$tests");;
api) a=(--cpus 12 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 7200 --sh "$tests");;
timed-one) a=("${t[@]}" --postgres-data-disk 40Gi --deadline 7200 --sh "$(timed '' 1 1 90m)");;
timed-full) a=("${t[@]}" --postgres-data-disk 100Gi --deadline 21600 --artifacts /work/tmp/bc-evidence --sh "$(timed "grep -q 8481C /proc/cpuinfo || exit 3;" 1000 3 350m)");;
*) exit 64;;
esac
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: $k at ${H:0:8}" --out $J.log "${a[@]}" > $J.err 2>&1
