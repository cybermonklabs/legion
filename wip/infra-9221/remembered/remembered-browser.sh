#!/usr/bin/env bash
set -euo pipefail
root=$PWD
out=/work/inbox-proof
mkdir -p "$out"
tested_base=$(cat "$RT_INPUTS/base.txt")
[[ $(git rev-parse HEAD) == "$tested_base" ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/dispatch && bun run build:contracts)

browser() {
  local group=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$group.json" bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=line,json --output "$out/$group" "$@" 2>&1 | tee "$out/$group.log" || code=$?
  printf '%s\n' "$code" > "$out/$group.exit"
}

status=0
while read -r arm tree; do
  cd "$root"
  git read-tree --reset -u "$tested_base"
  git apply --cached "$RT_INPUTS/$arm.patch"
  git diff --cached --name-only --diff-filter=AM -z | git checkout-index -f -z --stdin
  git diff --exit-code
  [[ $(git write-tree) == "$tree" ]]
  git write-tree > "$out/$arm.tree"
  git hash-object packages/dispatch/e2e/inbox-remembered-view.e2e.ts > "$out/$arm.spec-blob"
  [[ $(cat "$out/$arm.spec-blob") == f53ddb89aac8746b1675b21cdb01a2cdad20df9a ]]
  cd packages/dispatch
  bun run build:web:test
  [[ $(git write-tree) == "$tree" ]]
  case "$arm" in
    before-feature)
      browser "$arm" e2e/inbox-remembered-view.e2e.ts -g 'the Inbox restores its chosen view on reload and navigation until Clear filters'
      [[ $(cat "$out/$arm.exit") != 0 ]] || status=1
      ;;
    before-clear)
      browser "$arm" e2e/inbox-remembered-view.e2e.ts -g 'the remembered Inbox view stays with its login in the same browser'
      [[ $(cat "$out/$arm.exit") != 0 ]] || status=1
      ;;
    final)
      code=0
      NODE_OPTIONS=--max-old-space-size=6144 bun x --no-install tsc -b web/tsconfig.app.json e2e/tsconfig.json --pretty false 2>&1 | tee "$out/types.log" || code=$?
      printf '%s\n' "$code" > "$out/types.exit"
      (( code == 0 )) || status=1
      browser remembered e2e/inbox-remembered-view.e2e.ts
      browser navigation e2e/inbox-layout-widths.e2e.ts e2e/inbox.e2e.ts e2e/table-controls.e2e.ts -g 'crossing the split width keeps the open item|Search keeps its input|resizing from Search hands focus|resizing across the split preserves|a draft started in the automatic first pane|Search, active filters and compose|clearing the filter lists every question|k-needs-you: Blocked on you|k-keep: the Inbox (drawer keeps|keeps every field)'
      code=0
      bun run test:web web/src/features/inbox/Inbox.test.tsx --test-name-pattern 'New message.*(returns focus|hands the focus back)' 2>&1 | tee "$out/compose.log" || code=$?
      printf '%s\n' "$code" > "$out/compose.exit"
      for file in remembered navigation compose; do
        [[ $(cat "$out/$file.exit") == 0 ]] || status=1
      done
      ;;
    *) exit 64 ;;
  esac
done < "$RT_INPUTS/trees.txt"
exit "$status"
