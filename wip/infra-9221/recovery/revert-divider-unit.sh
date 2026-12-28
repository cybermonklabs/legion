#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 78b162469040930f79dc7d6fcebd8939c037e81e ]]
git apply --cached "$RT_INPUTS/candidate.patch"
path=packages/dispatch/web/src/features/inbox/PaneDivider.test.tsx
[[ $(git diff --cached --numstat) == $'0\t1\t'"$path" ]]
git checkout-index -f -- "$path"
git diff --exit-code
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
printf '%s\n' "$TESTED_BASE" "$CANDIDATE_COMMIT" > "$out/revisions.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
code=0
bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts \
  ./web/src/features/inbox/PaneDivider.test.tsx 2>&1 | tee "$out/divider.log" || code=$?
printf '%d\n' "$code" > "$out/divider.exit"
exit "$code"
