#!/usr/bin/env bash
# start-grow55.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; A=$(cat $S/$1); P=$(gzip -9c $S/proof/probe53.py | base64 -w0); G=$(gzip -9c $S/e55/packages/envoy/internal/dispatch/docs/block_index_pass.go | base64 -w0); GT=$(gzip -9c $S/e55/packages/envoy/internal/dispatch/docs/block_index_batches_test.go | base64 -w0); R=$(gzip -9c $S/proof/grow55.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: a pass that edits overtake, at ${A:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 6000 \
	--sh "export PROBE=$P GROW=$G GTEST=$GT; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
