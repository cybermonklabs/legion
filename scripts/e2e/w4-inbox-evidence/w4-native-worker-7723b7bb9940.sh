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
bun run build:contracts
bun run build:web:test

status=0
stage() {
  local name=$1 code=0
  shift
  "$@" || code=$?
  printf '%s\t%s\n' "$name" "$code" | tee -a "$out/stages.tsv"
  ((code == 0)) || status=$code
}
run() {
  local name=$1
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log"
  local code=$?
  ((code == 0)) || return "$code"
  jq -e '.stats.expected > 0 and .stats.unexpected == 0 and .stats.flaky == 0' "$out/$name.json" >/dev/null
}
units() {
  local name=$1
  shift
  bun run test:web "$@" 2>&1 | tee "$out/$name.log"
}
real=(--project=chromium --project=iphone)
if [[ "$W4_PHASE" == page ]]; then
  stage receipt run receipt "${real[@]}" e2e/inbox-one-read.e2e.ts e2e/inbox-number-live.e2e.ts e2e/inbox-thread-type.e2e.ts e2e/inbox-read-state.e2e.ts
  stage offline run offline "${real[@]}" e2e/inbox-compose.e2e.ts -g 'the first press shows a usable|New Message opens with no network|the drawer opens the same dialog'
  stage read-state units read-state web/src/features/threads/useMarkThreadRead.test.tsx web/src/features/inbox/ThreadBody.test.tsx web/src/features/inbox/read-state.test.tsx
  stage inbox units inbox web/src/features/inbox/Inbox.test.tsx web/src/features/inbox/Inbox.reading-view.test.tsx web/src/features/inbox/one-read.test.ts web/src/app.test.tsx
else
  stage compact run compact "${real[@]}" e2e/list-parts.e2e.ts e2e/inbox-compact-bar.e2e.ts e2e/inbox-filter-view.e2e.ts e2e/inbox-layout-widths.e2e.ts e2e/inbox-priority-rank.e2e.ts -g 'Inbox short|the Inbox priority tooltip|inbox-compact-bar|inbox-filter-view|inbox-layout-widths|Priority rank follows'
  stage read-state run read-state "${real[@]}" e2e/inbox-one-read.e2e.ts e2e/inbox-number-live.e2e.ts e2e/inbox-remembered-view.e2e.ts
  cp "$inputs/warning.e2e.ts" e2e/w4-account-warning.e2e.ts
  stage warning run warning --project=chromium e2e/w4-account-warning.e2e.ts
  stage narrow-units units narrow-units web/src/features/inbox/Inbox.done.test.tsx web/src/features/inbox/Inbox.test.tsx web/src/features/inbox/Inbox.reading-view.test.tsx web/src/features/inbox/Inbox.split-width.test.tsx web/src/features/inbox/grouping.test.ts web/src/features/inbox/one-read.test.ts
fi
stage types env NODE_OPTIONS=--max-old-space-size=6144 bun run typecheck
stub=(--project=stub --project=stub-phone e2e/inbox-reading-pane.stub.e2e.ts e2e/inbox-view.stub.e2e.ts e2e/inbox-threads.stub.e2e.ts e2e/keyboard-inbox.stub.e2e.ts)
prior=$status
stage old-recordings run old-recordings "${stub[@]}"
status=0
DISPATCH_E2E_STUB_RECORD=1 stage capture run capture "${stub[@]}"
if ((status == 0)); then
  git add -N -- e2e/__recordings__
  git diff --binary --full-index -- e2e/__recordings__ > "$out/recordings.patch"
  git diff --name-status -- e2e/__recordings__ > "$out/recordings.paths"
  stage replay run replay "${stub[@]}"
fi
((status == 0)) || exit "$status"
exit "$prior"
