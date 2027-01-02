#!/usr/bin/env bash
# start-giveway47.sh <commit file> <log name>: the queue's tests at a commit that origin holds.
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); F=$(base64 -w0 $S/jobfilter.py); R=$(gzip -9c $S/proof/giveway47.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: how many waiting writes go after the next batch at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 9000 \
	--sh "export FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
