#!/usr/bin/env bash
# start-store50.sh <commit file> <log name>: the queue's tests, controls and count, then store, refs and docs.
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); F=$(base64 -w0 $S/jobfilter.py); P=$(gzip -9c $S/proof/order_probe50_test.go | base64 -w0); R=$(gzip -9c $S/proof/store50.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: the order of writes and batches at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 14000 \
	--sh "export FILTER=$F PROBE=$P; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
