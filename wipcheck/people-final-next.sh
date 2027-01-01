#!/usr/bin/env bash
# people-final-next.sh COMMIT FROM: sets w-join to COMMIT, and makes the list of the faults whose result at FROM is old there; then the jobs of people-final-start.sh can start
set -euo pipefail
I=/legion/scratch/tmp/impl; commit=$1 from=$2
[ -z "$(git -C "$I/w-join" status --porcelain)" ] || { echo 'w-join is not clean' >&2; exit 2; }
git -C "$I/w-join" checkout -q --detach "$commit"; git -C "$I/w-join" log -1 --format='%H %s'
git -C "$I/w-join" diff --stat "$from" HEAD | cat
echo "build files changed: $(git -C "$I/w-join" diff --name-only "$from" HEAD -- '*BUILD.bazel' '*.bzl' MODULE.bazel .bazelrc | wc -l)"
python3 -I "$I/check/people-final-third.py" "$I/w-join" "$from" "$commit" | grep -vE '^  packages/' | cut -c1-330
