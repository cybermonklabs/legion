#!/usr/bin/env bash
# start-diag22.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); R=$(gzip -9c $S/proof/${3:-diag22.sh} | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: two docs tests at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 8 --mem 24Gi --work-disk 40Gi --postgres-cpus 4 --postgres-mem 6Gi --postgres-data-disk 20Gi --deadline 3600 \
	--sh "echo $R | base64 -d | gzip -d > /tmp/own.sh; bash /tmp/own.sh" > $S/jobs/$2.err 2>&1
