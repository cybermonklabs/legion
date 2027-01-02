#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; NEW=$(cat $S/C5); OLD=05b692c38a769b689c89ef3f4034cd2ef1eebedf
R=$(gzip -9c $S/proof/ends.sh | base64 -w0); F=$(base64 -w0 $S/jobfilter.py)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $NEW --title "INFRA-7364 background-callers: a pass ends beside a quick writer" --out $S/jobs/$1.log \
	--request-limits --cpus 14 --mem 48Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 7200 \
	--sh "export OLD=$OLD FILTER=$F; echo $R | base64 -d | gzip -d > /tmp/ends.sh; bash /tmp/ends.sh" > $S/jobs/$1.err 2>&1
