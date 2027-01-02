#!/usr/bin/env bash
# start-kinds54.sh <commit file before> <commit file after> <log name>
S=/legion/scratch/tmp/bc; A=$(cat $S/$2); P=$(gzip -9c $S/proof/kinds54.py | base64 -w0); M=$(gzip -9c $S/e52/packages/envoy/internal/dispatch/store/turn_order_test.go | base64 -w0); R=$(gzip -9c $S/proof/kinds54.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: the faults of the queue's model by kind at ${A:0:8}" --out $S/jobs/$3.log \
	--request-limits --cpus 8 --mem 24Gi --work-disk 60Gi --deadline 5000 \
	--sh "export PATCH=$P MODEL=$M BEFORE=$(cat $S/$1); echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$3.err 2>&1
