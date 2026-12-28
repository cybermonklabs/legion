#!/usr/bin/env bash
set -euo pipefail
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-units.XXXXXXXX")
out=/work/heading-unit-control-results
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts)

check_case() (
  local name=$1 status=0
  cd packages/dispatch
  bun run test:web web/src/features/inbox/Inbox.test.tsx -t 'Inbox shows an alert when Mark all read is stopped' 2>&1 | tee "$out/$name.log" || status=$?
  grep -Eq '^\((pass|fail)\) Inbox shows an alert when Mark all read is stopped ' "$out/$name.log"
  printf 'W19_HEADING_MARK_ALL %s %s\n' "$name" "$status" | tee -a "$out/verdict"
)

check_case baseline
env GIT_INDEX_FILE="$stage/candidate.index" git read-tree "$base"
env GIT_INDEX_FILE="$stage/candidate.index" git apply --cached "$stage/heading-visible.patch"
tree=$(env GIT_INDEX_FILE="$stage/candidate.index" git write-tree)
[[ $tree == "$(<"$stage/heading-visible.tree")" ]]
git read-tree -m -u "$base" "$tree"
[[ $(git write-tree) == "$tree" ]]
check_case heading
cat "$out/verdict"
