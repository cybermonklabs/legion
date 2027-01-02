#!/usr/bin/env bash
# start-final.sh <commit file> packages|timed-one <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); k=$2; J=$S/jobs/$3
F=$(base64 -w0 $S/jobfilter.py); R=$(gzip -9c $S/proof/final.sh | base64 -w0); N=$(paste -sd'|' $S/proof/api12.txt | gzip -9c | base64 -w0)
case $k in
packages) a=(--request-limits --cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 10800
	--sh "export FILTER=$F PACKAGES=\"${PACKAGES:-store refs graphcensus docs}\" APIPKGS=\"$(cat $S/proof/api12.pkgs)\"; export NAMED=\$(echo $N | base64 -d | gzip -d); echo $R | base64 -d | gzip -d > /tmp/final.sh; bash /tmp/final.sh");;
timed-one) a=(--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on
	--postgres-data-disk 40Gi --deadline 7200
	--sh "set -euo pipefail; grep -m1 'model name' /proc/cpuinfo; cd packages/envoy; LOCK_HOLDS_COPIES=1 LOCK_HOLDS_REPEAT=1 go test -count=1 -tags testhooks -v -timeout 90m -run '^TestMeasureLockHolds\$' ./internal/dispatch/docs 2>&1");;
*) exit 64;;
esac
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: $k at ${H:0:8}" --out $J.log "${a[@]}" > $J.err 2>&1
