#!/usr/bin/env bash
# launch-labels.sh <full head sha> <base sha>
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2; J=$N/jobs; S=${H:0:8}; T=$(git -C $N/clone rev-parse "$H^{tree}"); o=infra/INFRA-9586/tester-$S/labels43b.sh
gcloud storage cp -q $J/labels43b.sh gs://theorem-build-io/in/$o >/dev/null 2>&1; g=$(gcloud storage objects describe gs://theorem-build-io/in/$o --format='value(generation)')
mkdir -p $N/logs; "$LEGION_REMOTE_TEST" --ref "$H" --input "labels43b.sh=$o#$g@$(sha256sum $J/labels43b.sh | cut -d' ' -f1)" --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --artifacts /work/tester-proof --out $N/logs/labels-$S.log --tail 90 --sh "bash \"\$RT_INPUTS/labels43b.sh\" $H $T $BASE"
