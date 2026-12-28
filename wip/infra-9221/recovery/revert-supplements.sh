#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$CANDIDATE_COMMIT" ]]
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
printf '%s\n' "$TESTED_BASE" "$CANDIDATE_COMMIT" > "$out/revisions.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
status=0
hand_over=0
DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/hand-over.json" \
  bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --repeat-each=3 \
  --reporter=line,json --output "$out/hand-over" e2e/asked-of.e2e.ts \
  -g 'a person hands an ask to another person and it moves between the two Inboxes' \
  2>&1 | tee "$out/hand-over.log" || hand_over=$?
printf '%d\n' "$hand_over" > "$out/hand-over.exit"
if (( hand_over != 0 )); then status=$hand_over; fi
check_read=0
bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts \
  --test-name-pattern 'an Inbox message item reads its own conversation' \
  ./web/src/features/inbox/ThreadBody.test.tsx 2>&1 | tee "$out/single-read.log" || check_read=$?
printf '%d\n' "$check_read" > "$out/single-read.exit"
if (( check_read != 0 )); then status=$check_read; fi
exit "$status"
