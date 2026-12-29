#!/usr/bin/env bash
# INFRA-3663 #13935 mutant batch: scratch runner, not for merge. Sets Bazel up as
# bazel/full-suite.sh does, then runs mutants.py, which applies each mutant alone, runs the
# test that must fail it, records the failing line, and restores the tree.
set -euo pipefail
cd "$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
source bazel/full-suite.sh
resources=$(full_suite_resource_args /sys/fs/cgroup)
mapfile -t resource_args <<< "$resources"
bindir=$RUNNER_TEMP/census-bin
cache=${XDG_CACHE_HOME:-$HOME/.cache}/disk
mkdir -p "$cache" "$bindir"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel"
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
bash bazel/fetch-main-history.sh
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
base=$(git merge-base HEAD origin/main)
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
printf 'MUTANTS_SETUP head=%s base=%s at=%s\n' "$(git rev-parse HEAD)" "$base" "$(date -u +%FT%TZ)"
exec python3 -u scratch/budget-mutants/mutants.py "$bindir/bazel" "$cache" "$base" "$snapshots" "${resource_args[@]}"
