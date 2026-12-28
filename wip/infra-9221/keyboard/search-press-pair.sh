#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == e696b8192ce5fd5a475a1ca12a6879690c33a14e ]]
[[ $(git write-tree) == 4aae95aeec30f2d3d76a3bf366598cdf6e93ef81 ]]
git write-tree > "$out/published-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/dispatch && bun run build:contracts)
fixture=useInboxLayout.search-press.test.tsx
path=web/src/features/inbox/$fixture
cp "$RT_INPUTS/$fixture" "packages/dispatch/$path"
cp "$RT_INPUTS/$fixture" "$out/"
run() {
  local group=$1 code=0
  (cd packages/dispatch && bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts "./$path") \
    2>&1 | tee "$out/$group.log" || code=$?
  printf '%d\n' "$code" > "$out/$group.exit"
  return "$code"
}
if run published; then
  echo 'The published hook did not reproduce the Search race.'
  exit 1
fi
git apply --cached "$RT_INPUTS/candidate.patch"
git diff --cached --no-renames --name-only --diff-filter=AM -z | git checkout-index -f -z --stdin
git diff --exit-code
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
run candidate
