#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7723b7bb9940fb53160baed42a8158879c122b7c
git apply --cached --whitespace=nowarn "$inputs/source.patch"
git apply --whitespace=nowarn "$inputs/source.patch"
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = "${W4_EXPECTED_TREE:?}"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
status=0
NODE_OPTIONS=--max-old-space-size=6144 bun run typecheck 2>&1 | tee "$out/types.log" || status=$?
printf 'types\t%s\n' "$status" | tee "$out/stages.tsv"
exit "$status"
