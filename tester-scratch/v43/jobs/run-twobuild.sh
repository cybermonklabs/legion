#!/usr/bin/env bash
# run-twobuild.sh <full head> <base>
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 BASE=$2 S=${1:0:8} J=$N/jobs; o=infra/INFRA-9586/tester-$S/twobuild-remote.sh; gcloud storage cp -q $J/twobuild-remote.sh gs://theorem-build-io/in/$o >/dev/null 2>&1; g=$(gcloud storage objects describe gs://theorem-build-io/in/$o --format='value(generation)'); read -r R L M < $J/$S/inputs-pos
"$LEGION_REMOTE_TEST" --ref $H --input "twobuild-remote.sh=$o#$g@$(sha256sum $J/twobuild-remote.sh | cut -d' ' -f1)" --input "mut41.tar.gz=$M" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $N/logs/twobuild-$S.log --tail 60 --sh "bash \"\$RT_INPUTS/twobuild-remote.sh\" $H $BASE"
