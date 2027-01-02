#!/usr/bin/env bash
# two-builds.sh <ref> <release tag>: c-two-builds, the two-build tests of <ref> beside a release, with their cases and missing tables counted.
set -euo pipefail
K=$(cd "$(dirname "$0")" && pwd) RIG=${RIG:-$TMPDIR/rig-10519} ref=$1 tag=$2
d=$RIG/out/two-${ref:0:12}-$tag; mkdir -p "$d"; cd "$d"; t=//packages/envoy/cmd/dispatch:dispatch_twobuild_previous
"$LEGION_REMOTE_TEST" --ref "$ref" --two-builds-previous "$tag" --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi --bazel ${t}_test --bazel ${t}_documents_test --title "two builds at ${ref:0:12} beside $tag" --out two.log >two.run 2>&1 || echo "the run failed: exit $?"
run=$(grep -ohE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' two.run | head -1); echo "run $run"
rm -rf files; mkdir files; gcloud storage cp "gs://theorem-build-io-us-central1/results/legion/$run/artifacts.tar.gz" - 2>/dev/null | tar -xz -C files
python3 -I "$K/count.py" files "$K/eleven.txt" | tee count.txt
grep -rhoE 'previous build \([0-9a-f]{12}\)' files --include=test.log | sort | uniq -c
