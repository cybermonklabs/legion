#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 74add55017c7fc4c4ccfd0375b2b00552d33bb89 ]]
git apply --cached "$RT_INPUTS/source.patch"
[[ $(git write-tree) == 0a44f30793f9f91c08c69b019940cea157f60f9e ]]
if [[ -f $RT_INPUTS/reader.patch ]]; then git apply --cached "$RT_INPUTS/reader.patch"; fi
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/tree.txt"
git diff --cached --no-renames --name-only --diff-filter=AM -z | git checkout-index -f -z --stdin
git diff --cached --no-renames --name-only --diff-filter=D -z | xargs -0r rm --
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree | tee "$out/app-tree.txt"
for driver in "$RT_INPUTS"/*.e2e.ts; do
  name=${driver##*/}
  test ! -e "e2e/$name"
  cp -- "$driver" "e2e/$name"
  cp -- "$driver" "$out/$name"
done
status=0
run() {
  local name=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%d\n' "$code" > "$out/$name.exit"
  if (( code != 0 )); then status=$code; fi
}
run fences --project=chromium e2e/inbox-approval-activation.e2e.ts
run idle-snooze --project=chromium e2e/inbox-idle-snooze-fold.e2e.ts
if [[ $KIND == baseline ]]; then exit "$status"; fi
code=0
NODE_OPTIONS=--max-old-space-size=6144 bun x --no-install tsc -b web/tsconfig.app.json e2e/tsconfig.json --pretty false 2>&1 | tee "$out/types.log" || code=$?
printf '%d\n' "$code" > "$out/types.exit"
if (( code != 0 )); then status=$code; fi
run preview --project=chromium --project=iphone e2e/inbox-approval-reader.e2e.ts
run guards --project=chromium e2e/inbox-reading-pane.e2e.ts -g 'compact approval ignores|compact approval waits|compact approval keeps|compact approval refuses|a on an approval drawer row'
run discussion --project=chromium e2e/inbox-approval-message.e2e.ts -g 'an Inbox approval draws one conversation|a request naming the spec and the Verification document'
run long --project=chromium e2e/reader-discussion.e2e.ts
run pending --project=chromium e2e/keyboard-inbox.e2e.ts -g 'Escape during a pending bulk snooze|the bulk picker is inert'
run schedules --project=chromium e2e/keyboard-schedule.e2e.ts -g 'Escape during a pending bulk snooze'
run saved --project=chromium e2e/inbox-remembered-view.e2e.ts
run related --project=chromium e2e/inbox-layout-widths.e2e.ts -g 'Search keeps its input|resizing across the split preserves|a draft started in the automatic first pane'
run original-layout --project=chromium e2e/keyboard-complete.e2e.ts e2e/inbox-approval-message.e2e.ts -g 'k-pane-head|approval controls hold at the pane foot'
exit "$status"
