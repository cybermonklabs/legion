#!/usr/bin/env bash
# start-grow57.sh <commit file> <log name>: the edits in e55 on a commit, their tests and controls.
S=/legion/scratch/tmp/bc; A=$(cat $S/$1); E=$(gzip -9c $S/proof/e55.patch | base64 -w0); R=$(gzip -9c $S/proof/grow57.sh | base64 -w0)
echo "edits ${#E}"
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: the growing batch and the repair that tries again, at ${A:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 14 --mem 32Gi --work-disk 60Gi --postgres-cpus 6 --postgres-mem 8Gi --postgres-data-disk 40Gi --deadline 6000 \
	--sh "export PROBE= EDITS=$E; echo $R | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh" > $S/jobs/$2.err 2>&1
