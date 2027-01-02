#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; A=$(cat $S/$1); K=$(gzip -9c $S/proof/kinds58.py | base64 -w0); R=$(gzip -9c $S/proof/model63.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: the queue beside #22017, 160,000 plays at ${A:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 10 --mem 24Gi --work-disk 60Gi --deadline 4000 \
	--sh "export KINDS=$K; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
