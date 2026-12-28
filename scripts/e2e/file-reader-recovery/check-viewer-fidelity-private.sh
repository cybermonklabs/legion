#!/usr/bin/env bash
set -euo pipefail

phase=$1
pinned=$2
expected_tree=$3
bundle=$RT_INPUTS/viewer.bundle
git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
git switch --detach "$pinned"
test "$(git rev-parse 'HEAD^{tree}')" = "$expected_tree"
printf 'VIEWER_FIDELITY_PHASE=%s COMMIT=%s TREE=%s\n' "$phase" "$pinned" "$expected_tree"
root=$(pwd)
mkdir -p /work/out
case "$phase" in
  red)
    sha256sum "$RT_INPUTS/viewer-red.patch"
    git apply "$RT_INPUTS/viewer-red.patch"
    git diff --name-status
    ;;
  green)
    sha256sum "$RT_INPUTS/markdown-timing.e2e.ts" "$RT_INPUTS/table-timing.e2e.ts" "$RT_INPUTS/object-store-witness.patch"
    cp "$RT_INPUTS/markdown-timing.e2e.ts" packages/dispatch/e2e/measure-verified-markdown.e2e.ts
    cp "$RT_INPUTS/table-timing.e2e.ts" packages/dispatch/e2e/measure-verified-table.e2e.ts
    git apply "$RT_INPUTS/object-store-witness.patch"
    ;;
  *) exit 64 ;;
esac
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd "$root/packages/dispatch"
bun run build:contracts

status=0
check() {
  local name=$1 expected=$2 result=0
  shift 2
  "$@" || result=$?
  printf 'VIEWER_FIDELITY_CHECK %s exit=%d expected=%d\n' "$name" "$result" "$expected"
  if [[ "$result" != "$expected" ]]; then status=1; fi
}

browser() {
  local name=$1 expected=$2 list
  shift 2
  local -a pw=(env DATABASE_URL="$LEGION_TEST_PG_DSN" bunx --no-install playwright test
    --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0)
  list=$("${pw[@]}" "$@" --list --reporter=list)
  printf '%s\n' "$list"
  [[ "$list" =~ Total:\ [1-9][0-9]*\ test ]] || return 2
  check "$name" "$expected" env PLAYWRIGHT_JSON_OUTPUT_FILE="/work/out/$name.json" \
    "${pw[@]}" --reporter=list,json --output="/work/out/$name" "$@"
}

if [[ "$phase" == red ]]; then
  check table-red-unit 1 bun run test:web web/src/features/artifacts/delimited.test.ts \
    -t 'rejects (text after a closing CSV quote|a quote inside an unquoted TSV field)'
  bun run build:web:test
  browser viewer-red 1 e2e/file-views-table.e2e.ts e2e/file-views-markdown.e2e.ts --grep "$4"
else
  check table-unit 0 bun run test:web \
    web/src/features/artifacts/delimited.test.ts web/src/features/artifacts/logged-table.test.ts
  check reading-surface 0 bun run test:web web/src/features/refs/markdown-surfaces.test.tsx
  check typecheck 0 env NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck
  cd "$root/packages/proof-editor"
  check parser-and-raw-html 0 bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline \
    tests/parser-patches-cost.test.ts tests/parse-order.test.ts src/tests/raw-html-import.test.ts
  cd "$root/packages/dispatch"
  bun run build:web:test
  browser viewer-fidelity 0 e2e/file-views-markdown.e2e.ts e2e/file-views-table.e2e.ts
  pg_bin=/usr/lib/postgresql/18/bin
  check html-isolation 0 env -u DATABASE_URL DISPATCH_E2E_PG_BIN="$pg_bin" \
    PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/html-isolation.json \
    bunx --no-install playwright test --config e2e/playwright.config.ts --project=chromium \
    --project=firefox --project=webkit --workers=1 --retries=0 --reporter=list,json \
    --output=/work/out/html-isolation e2e/file-views-html.e2e.ts \
    --grep "a signed-in reader's HTML frame"
  browser reader-view 0 e2e/reading-pages.e2e.ts --grep artifact-file-markdown
  browser viewer-timing 0 e2e/measure-verified-markdown.e2e.ts e2e/measure-verified-table.e2e.ts
  browser csv-policy 0 e2e/csp.e2e.ts --grep issue-file-csv
  cd "$root/packages/envoy"
  check object-store-api 0 env DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
    go test -v -count=1 -run '^(TestAnAuthorizedFilePageReadsItsS3Object|TestUploadsGoToTheFileStoreAndAreServedFromIt|TestAClearedRowIsAnsweredByWhatTheStoreSays)$' ./internal/dispatch/api
fi
exit "$status"
