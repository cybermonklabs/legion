#!/usr/bin/env bash
# start-last44.sh <commit file> <log name>: the last batch's tests at a commit that origin holds.
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); F=$(base64 -w0 $S/jobfilter.py); R=$(gzip -9c $S/proof/last44.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: the last batch of an index at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 12000 \
	--sh "export FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
