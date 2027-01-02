#!/usr/bin/env bash
# start-full40.sh <commit file> <docs|rest|api>: the full run of one part at a commit that origin holds.
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); F=$(base64 -w0 $S/jobfilter.py); R=$(gzip -9c $S/proof/full42-$2.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: full run of $2 at ${H:0:8}" --out $S/jobs/full42-$2.log \
	--request-limits --cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 14400 \
	--sh "export FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/full.sh; bash /tmp/full.sh" > $S/jobs/full42-$2.err 2>&1
