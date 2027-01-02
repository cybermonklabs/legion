#!/usr/bin/env bash
# start-waits53.sh <commit file before> <commit file after> <main file> <log name>
S=/legion/scratch/tmp/bc; A=$(cat $S/$2); P=$(gzip -9c $S/proof/probe53.py | base64 -w0); M=$(gzip -9c $S/e52/packages/envoy/internal/dispatch/store/turn_order_test.go | base64 -w0); R=$(gzip -9c $S/proof/waits53.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: how long a step waits, before and after, at ${A:0:8}" --out $S/jobs/$4.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 5000 \
	--sh "export PROBE=$P MODEL=$M BEFORE=$(cat $S/$1) AFTER=$A MAINC=$(cat $S/$3); echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$4.err 2>&1
