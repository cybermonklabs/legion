#!/usr/bin/env bash
set -euo pipefail

pinned=$1
expected_tree=$2
bundle=$RT_INPUTS/viewer.bundle
git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
git switch --detach "$pinned"
test "$(git rev-parse 'HEAD^{tree}')" = "$expected_tree"
printf 'VIEWER_BROWSER_COMPOSITION=%s TREE=%s\n' "$pinned" "$expected_tree"

pg_bin=/usr/lib/postgresql/18/bin
test -x "$pg_bin/initdb"
test -x "$pg_bin/pg_ctl"
mkdir -p /work/out
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test

selected=(e2e/file-views-html.e2e.ts e2e/file-views-media.e2e.ts
  --grep "a signed-in reader's HTML frame|a real sign-out refuses media version")
browser=(env -u DATABASE_URL DISPATCH_E2E_PG_BIN="$pg_bin" bunx --no-install playwright test
  --config e2e/playwright.config.ts --project=chromium --project=firefox --project=webkit
  --workers=1 --retries=0)
list=$("${browser[@]}" "${selected[@]}" --list --reporter=list)
printf '%s\n' "$list"
[[ "$list" == *'Total: 9 tests in 2 files'* ]]
env PLAYWRIGHT_JSON_OUTPUT_FILE=/work/out/html-media.json "${browser[@]}" "${selected[@]}" \
  --reporter=list,json --output=/work/out/html-media
