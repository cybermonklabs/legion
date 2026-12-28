#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}"
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 && -z $(git status --porcelain) ]]
git apply --index "$RT_INPUTS/server.patch"
[[ $(git write-tree) == $(cat "$RT_INPUTS/server-tree") ]]
git apply --index "$RT_INPUTS/reader.patch"
combined=$(git write-tree)
[[ $combined == $(cat "$RT_INPUTS/combined-tree") ]]
assets=$(mktemp -d "${TMPDIR:?}/reference-mounted60.XXXXXXXX")
tar -xzf "$RT_INPUTS/mounted-fixtures" -C "$assets" --no-same-owner --no-same-permissions -- \
    INPUTS.sha256 original-acceptance.tar.gz run-mounted.sh task64_mounted_host_test.go \
    task64_mounted_test.go verify-mounted.py
env MOUNTED_INPUTS="$assets" MOUNTED_CANDIDATE_TREE="$combined" bash "$assets/run-mounted.sh"
