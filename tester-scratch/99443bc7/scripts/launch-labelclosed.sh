#!/usr/bin/env bash
# launch-labels.sh <full head sha> <base sha>
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2; J=$N/jobs; S=${H:0:8}; T=$(git -C $N/clone rev-parse "$H^{tree}"); o=infra/INFRA-9586/tester-$S/labelsclosed.sh
gcloud storage cp -q $J/labelsclosed.sh gs://theorem-build-io/in/$o >/dev/null 2>&1; g=$(gcloud storage objects describe gs://theorem-build-io/in/$o --format='value(generation)')
mkdir -p $N/logs; "$LEGION_REMOTE_TEST" --ref "$H" --input "labelsclosed.sh=$o#$g@$(sha256sum $J/labelsclosed.sh | cut -d' ' -f1)" --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --artifacts /work/tester-proof --out $N/logs/labelclosed-$S.log --tail 90 --sh "bash \"\$RT_INPUTS/labelsclosed.sh\" $H $T $BASE"
