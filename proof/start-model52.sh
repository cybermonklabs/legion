#!/usr/bin/env bash
# start-store50.sh <commit file> <log name>: the queue's tests, controls and count, then store, refs and docs.
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); P=$(gzip -9c $S/e52/packages/envoy/internal/dispatch/store/turn_order_test.go | base64 -w0); R=$(gzip -9c $S/proof/model52.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: the model of the queue at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 5000 \
	--sh "export PROBE=$P; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
