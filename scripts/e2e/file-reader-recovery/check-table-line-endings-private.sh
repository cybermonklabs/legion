#!/usr/bin/env bash
set -euo pipefail

pinned=$1
expected_tree=$2
base=18a8b248b8ac2a81289c3b7f771f15ae8d2880b0
base_tree=687eeec1d43343b3520b643b2a5a075145a173c4
bundle=$RT_INPUTS/viewer.bundle
patch=$RT_INPUTS/table-tests.patch
root=$PWD
mkdir -p /work/out

git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
checkout() {
  git switch --detach "$1"
  test "$(git rev-parse 'HEAD^{tree}')" = "$2"
  printf 'TABLE_LINE_ENDINGS_COMMIT=%s TREE=%s\n' "$1" "$2"
}

status=0
check() {
  local name=$1 expected=$2 actual=0
  shift 2
  "$@" || actual=$?
  printf 'TABLE_LINE_ENDINGS_CHECK %s actual=%d expected=%d\n' "$name" "$actual" "$expected"
  if [[ "$actual" != "$expected" ]]; then status=1; fi
}

browser() {
  local name=$1 expected=$2 cases=$3 list
  shift 3
  local -a pw=(env DATABASE_URL="$LEGION_TEST_PG_DSN" bunx --no-install playwright test
    --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0)
  list=$("${pw[@]}" "$@" --list --reporter=list)
  printf '%s\n' "$list"
  if [[ "$list" != *"Total: $cases test"* ]]; then
    printf 'Expected %s selected cases for %s\n' "$cases" "$name" >&2
    exit 2
  fi
  check "$name" "$expected" env PLAYWRIGHT_JSON_OUTPUT_FILE="/work/out/$name.json" \
    "${pw[@]}" --reporter=list,json --output="/work/out/$name" "$@"
}

checkout "$base" "$base_tree"
sha256sum "$patch"
git apply "$patch"
git diff --name-status
git diff --exit-code "$pinned" -- packages/dispatch/e2e/file-views-table.e2e.ts \
  packages/dispatch/web/src/features/artifacts/delimited.test.ts
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
check table-unit-red 1 bun run test:web web/src/features/artifacts/delimited.test.ts \
  -t 'ignores a final blank|rejects a bare carriage return|preserves a carriage return'
bun run build:web:test
browser table-browser-red 1 2 e2e/file-views-table.e2e.ts \
  --grep 'table size and dimensions keep their stated limits|a bare carriage return in TSV'

cd "$root"
git apply --reverse "$patch"
checkout "$pinned" "$expected_tree"
git diff --quiet "$base" "$pinned" -- bun.lock packages/dispatch/package.json packages/contracts
cd packages/dispatch
check table-unit 0 bun run test:web web/src/features/artifacts/delimited.test.ts \
  web/src/features/artifacts/logged-table.test.ts web/src/features/artifacts/file-words.test.ts
check typecheck 0 env NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck
bun run build:web:test
browser table-browser 0 11 e2e/file-views-table.e2e.ts
browser table-policy 0 2 e2e/csp.e2e.ts --grep issue-file-csv
sha256sum "$RT_INPUTS/table-timing.e2e.ts"
cp "$RT_INPUTS/table-timing.e2e.ts" e2e/measure-verified-table.e2e.ts
browser table-timing 0 1 e2e/measure-verified-table.e2e.ts
exit "$status"
