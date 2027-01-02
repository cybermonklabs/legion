#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; NEW=$(cat $S/C6); OLD=05b692c38a769b689c89ef3f4034cd2ef1eebedf
R=$(gzip -9c $S/proof/newtest.sh | base64 -w0); F=$(base64 -w0 $S/jobfilter.py)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $NEW --title "INFRA-7364 background-callers: the test of the unfinished pass, three ways" --out $S/jobs/$1.log \
	--request-limits --cpus 4 --mem 16Gi --postgres-cpus 2 --postgres-mem 4Gi --deadline 1800 \
	--sh "export OLD=$OLD FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/ends.sh; bash /tmp/ends.sh" > $S/jobs/$1.err 2>&1
