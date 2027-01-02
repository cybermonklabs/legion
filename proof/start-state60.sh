#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); ST=$(gzip -9c $S/proof/state56.py | base64 -w0); R=$(gzip -9c $S/proof/state60.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: eleven plays of the queue at ${H:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 6 --mem 12Gi --work-disk 40Gi --deadline 2400 \
	--sh "export STATE=$ST; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
