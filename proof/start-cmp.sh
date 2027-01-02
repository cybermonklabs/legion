#!/usr/bin/env bash
# start-cmp.sh <log name> <"name=sha ...">
F=$(base64 -w0 /legion/scratch/tmp/bc/jobfilter.py); R=$(gzip -9c /legion/scratch/tmp/bc/proof/cmp.sh | base64 -w0)
T=$(grep -vE '^TestASettleThatStopsBetweenPartsEndsAsOneThatDidNot$' /legion/scratch/tmp/bc/proof/api-tests.txt | paste -sd'|' | gzip -9c | base64 -w0)
ref=${2##*=}
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref "$ref" --out /legion/scratch/tmp/bc/jobs/$1.log --sh "export FILTER=$F RUNS='$2'; export PARTS='$(paste -sd"|" /legion/scratch/tmp/bc/proof/parts-tests.txt)'; export REACHED=\$(echo $T | base64 -d | gzip -d); echo $R | base64 -d | gzip -d > /tmp/cmp.sh; bash /tmp/cmp.sh" > /legion/scratch/tmp/bc/jobs/$1.err 2>&1
