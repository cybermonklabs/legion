#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$TESTED_BASE" ]]
if [[ -f $RT_INPUTS/merged.patch ]]; then
  git apply --cached "$RT_INPUTS/merged.patch"
  git diff --cached --name-only --diff-filter=AM -z | git checkout-index -f -z --stdin
  git diff --exit-code
fi
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
status=0
run() {
  local name=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%d\n' "$code" > "$out/$name.exit"
  if (( code != 0 )); then status=$code; fi
}
run done e2e/done.e2e.ts -g 'done items at .*the reading column.s width'
run options e2e/ask-card-menu.e2e.ts -g 'in the Inbox 1 to 8'
run held e2e/held-focus.e2e.ts -g 'Inbox (Ship option|Other option) keeps keyboard focus'
run approval e2e/inbox-answer-dismisses.e2e.ts -g 'an answer or an Approve .* at (1280|1024) px'
run priority e2e/inbox-reading-pane.e2e.ts -g 'picker keeps a pick on screen: the priority on an Inbox row'
run range e2e/inbox-range-select.e2e.ts -g 'the anchor of a range is the row marked last without the shift key|a range action whose rows stood above|a range action on the list.s last rows|a range action whose next row stands wholly out of sight'
run layout e2e/layout.e2e.ts -g 'at a 20 px default font the navigation is reachable and the shell draws nothing over the page'
exit "$status"
