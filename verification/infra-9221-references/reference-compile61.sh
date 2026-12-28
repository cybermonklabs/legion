#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}"
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == 9b79388431f8951b42a87f7a585f4ce8e85188b9 && -z $(git status --porcelain) ]]
mkdir -p "$RT_ARTIFACTS"
git apply --index "$RT_INPUTS/server.patch"
tree=$(git write-tree)
[[ $tree == $(cat "$RT_INPUTS/server-tree") ]]
printf '%s\n' "$tree" > "$RT_ARTIFACTS/tree.txt"
go -C "$RT_ROOT/packages/envoy" version | tee "$RT_ARTIFACTS/go-version.txt"
compiled=$(mktemp -d ${TMPDIR:?}/reference-compile61.XXXXXXXX)
status=0
go -C "$RT_ROOT/packages/envoy" test -c -o "$compiled/dispatch-api.test" ./internal/dispatch/api \
    2>&1 | tee "$RT_ARTIFACTS/compile-api.log" || status=$?
printf 'compile-api %s\n' "$status" | tee "$RT_ARTIFACTS/status.txt"
(( status == 0 ))
[[ -s $compiled/dispatch-api.test && -x $compiled/dispatch-api.test ]]
sha256sum "$compiled/dispatch-api.test" | tee "$RT_ARTIFACTS/api-test-binary.txt"
git diff --exit-code
