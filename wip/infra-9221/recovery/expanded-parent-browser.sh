#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 5aaa5d2a097b703a9d2bd629f2c1d30ae5fdbf66 ]]
[[ $(git write-tree) == 90bba4d79dd282a421b9f3751d38600ee4093d11 ]]
git write-tree | tee "$out/app-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
status=0
run() {
  local name=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%d\n' "$code" > "$out/$name.exit"
  if (( code != 0 )); then status=$code; fi
}
run list-parts --project=chromium e2e/list-parts.e2e.ts -g 'Inbox reading pane and phone reading view draw each ask.s priority control'
run landing --project=chromium e2e/focus-after-landing.e2e.ts -g 'Answer by Enter in an option at (1024|1280) px|Snooze selected from the keyboard with Later folded at 1280 px|Request changes on an approval at 1280 px|Request changes on an approval at 1024 px as the last item|Assign to me at 1280 px|Approve on an approval at 1280 px'
run hand-over --project=chromium --repeat-each=3 e2e/asked-of.e2e.ts -g 'a person hands an ask to another person and it moves between the two Inboxes'
run change-answer --project=chromium --project=webkit e2e/table-controls-interactions.e2e.ts -g 'Change answer opens the answer form with its first choice whole in the window'
run strip-selection --project=chromium --project=iphone --project=webkit e2e/table-controls-interactions.e2e.ts -g 'at 390 the Inbox selection bar replaces the reading strip, and clearing it focuses the open item.s scroller'
run keep --project=chromium e2e/table-controls.e2e.ts -g 'k-keep: the Inbox keeps every field, sort, grouping, view, Mark all read and clear it had'
exit "$status"
