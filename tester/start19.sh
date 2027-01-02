#!/usr/bin/env bash
# start.sh <out log> <body run after the setup>
set -euo pipefail
B=$(base64 -w0 "$CASES")
S='set -euo pipefail
mkdir -p /work/tmp /work/bin
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel /work/tmp/bazel-bin; chmod 755 /work/tmp/bazel-bin; export BZL=/work/tmp/bazel-bin
export LEGION_BASE_SHA='"$PLANT_HEAD"'
python3 bazel/stage-change-base.py "$LEGION_BASE_SHA" /work/tmp/snapshots
export LEGION_BASE_SNAPSHOTS=/work/tmp/snapshots
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/tmp/bun.log 2>&1
echo '"$B"' | base64 -d > /work/tmp/cases.txz
python3 -I -c "import tarfile; tarfile.open(\"/work/tmp/cases.txz\").extractall(\"/work/tmp\", filter=\"data\")"
'"$2"
exec "$LEGION_REMOTE_TEST" --ref "$PLANT_HEAD" --class build-nosandbox-spot --cpus 16 --mem 32Gi --work-disk 96Gi --deadline 10800 --tail 400 --out "$1" --sh "$S"
