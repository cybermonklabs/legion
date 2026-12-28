#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
output=/work/w18-compare-types
mkdir -p "$output"
expected_base=7f90c8bb2e5a29316cb9d016ea51dae17d25b04e
expected_tree=e2b55f4e921354993e6e3e592532bc1cb7e76799
[[ $(git rev-parse HEAD) == "$expected_base" ]]
git diff --exit-code HEAD
printf 'main %s\n' "$(git rev-parse HEAD^{tree})" | tee "$output/trees.txt"
sha256sum "$input/compare-types.sh" "$input/quote-delivery.patch" | tee "$output/inputs.sha256"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts

typecheck() (
  cd packages/dispatch
  env NODE_OPTIONS=--max-old-space-size=6144 node -p 'require("node:v8").getHeapStatistics().heap_size_limit / 1024 / 1024' | tee "$output/$1-heap-mib.txt"
  local result=0
  env NODE_OPTIONS=--max-old-space-size=6144 /usr/bin/time -v bun run typecheck > "$output/$1.log" 2>&1 || result=$?
  printf '%s\n' "$result" > "$output/$1.exit"
  cat "$output/$1.log"
  printf '%s typecheck exit=%d\n' "$1" "$result"
)

typecheck main
git apply --index --check "$input/quote-delivery.patch"
git apply --index "$input/quote-delivery.patch"
tree=$(git write-tree)
[[ $tree == "$expected_tree" ]]
printf 'candidate %s\n' "$tree" | tee -a "$output/trees.txt"
typecheck candidate
for lane in main candidate; do
  grep -E 'error TS[0-9]+:' "$output/$lane.log" | sort > "$output/$lane.diagnostics" || :
  grep -E 'FATAL ERROR|Allocation failed|Killed|Maximum resident' "$output/$lane.log" || :
done
printf 'TypeScript diagnostics added or removed\n'
diff -u "$output/main.diagnostics" "$output/candidate.diagnostics" || :
[[ $(cat "$output/main.exit") == 0 && $(cat "$output/candidate.exit") == 0 ]]
