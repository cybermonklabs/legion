#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$TESTED_BASE" ]]
git apply --index "$RT_INPUTS/candidate.patch"
git diff --exit-code
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
printf '%s\n' "$TESTED_BASE" "$CANDIDATE_COMMIT" > "$out/revisions.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
status=0
run() {
  local name=$1 project=$2 code=0
  shift 2
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bun x --no-install playwright test -c e2e/playwright.config.ts --project="$project" --workers=1 --retries=0 --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%d\n' "$code" > "$out/$name.exit"
  if (( code != 0 )); then status=$code; fi
}
run 1004 chromium e2e/done.e2e.ts -g 'done items at .*the reading column.s width'
run 1006 chromium e2e/focus-after-close.e2e.ts -g '(Dismiss|Move to Inbox) in the reading view at 1024 px with (next row|previous row|empty list) hands off focus'
run 1008 chromium e2e/list-parts.e2e.ts -g 'Inbox reading pane and phone reading view draw each ask.s priority control'
run 1032 chromium e2e/focus-after-landing.e2e.ts -g 'Answer by Enter in an option at (1024|1280) px|Snooze selected from the keyboard with Later folded at 1280 px|Request changes on an approval at 1280 px|Request changes on an approval at 1024 px as the last item|Assign to me at 1280 px|Approve on an approval at 1280 px|below 1280 px'
run 1035 chromium e2e/ask-card-menu.e2e.ts -g 'in the Inbox 1 to 8'
run 1038 chromium --repeat-each=3 e2e/asked-of.e2e.ts -g 'a person hands an ask to another person and it moves between the two Inboxes'
run 1048 chromium e2e/held-focus.e2e.ts -g 'Inbox (Ship option|Other option) keeps keyboard focus'
run 1062 chromium e2e/inbox-answer-dismisses.e2e.ts -g 'an answer or an Approve .* at 1280 px'
run 1064 chromium e2e/inbox-reading-pane.e2e.ts -g 'picker keeps a pick on screen: the priority on an Inbox row'
run 1065 chromium e2e/inbox-range-select.e2e.ts -g 'the anchor of a range is the row marked last without the shift key|a range action whose rows stood above|a range action on the list.s last rows|a range action whose next row stands wholly out of sight'
run 1071 chromium e2e/layout.e2e.ts -g 'at a 20 px default font the navigation is reachable and the shell draws nothing over the page'
change='Change answer opens the answer form with its first choice whole in the window'
strip='at 390 the Inbox selection bar replaces the reading strip, and clearing it focuses the open item.s scroller'
run 2145 chromium e2e/table-controls-interactions.e2e.ts -g "$change"
run 2146 chromium --project=iphone e2e/table-controls-interactions.e2e.ts -g "$strip"
run 2150 webkit e2e/table-controls-interactions.e2e.ts -g "$strip"
run 2152 webkit e2e/table-controls-interactions.e2e.ts -g "$change"
run 2156 chromium e2e/table-controls.e2e.ts -g 'k-keep: the Inbox keeps every field, sort, grouping, view, Mark all read and clear it had'
check_read=0
bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts \
  --test-name-pattern 'an Inbox message item reads its own conversation' \
  ./web/src/features/inbox/ThreadBody.test.tsx 2>&1 | tee "$out/single-read.log" || check_read=$?
printf '%d\n' "$check_read" > "$out/single-read.exit"
if (( check_read != 0 )); then status=$check_read; fi
exit "$status"
