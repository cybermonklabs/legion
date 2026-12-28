#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == "$TESTED_BASE" ]]
[[ $(git write-tree) == 3ff040eb79a6b857bc0ae52958ab392f78c98867 ]]
git write-tree > "$out/control.tree"
printf '%s\n' "$TESTED_BASE" "$CANDIDATE_COMMIT" > "$out/revisions.txt"
fixture=recovery-contents-font.e2e.ts
cp "$RT_INPUTS/$fixture" "packages/dispatch/e2e/$fixture"
sha256sum "packages/dispatch/e2e/$fixture" > "$out/fixture.sha256"
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/dispatch && bun run build:contracts)
run_browser() (
  cd packages/dispatch
  local_arm=$1
  bun run build:web:test
  code=0
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$local_arm.json" bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=line,json --output "$out/$local_arm" "e2e/$fixture" 2>&1 | tee "$out/$local_arm.log" || code=$?
  printf '%d\n' "$code" > "$out/$local_arm.exit"
)
run_browser control
status=0
[[ $(cat "$out/control.exit") == 1 ]] || status=1
jq -e '.stats.unexpected == 1 and .stats.expected == 0 and .stats.skipped == 0' "$out/control.json" || status=1
rg -q 'the Contents pane is absent, so Outline must be reachable' "$out/control.log" || status=1
rg -q '24px default font at a 1280px viewport' "$out/control.log" || status=1
git apply --cached "$RT_INPUTS/candidate.patch"
git diff --cached --name-only -z | git checkout-index -f -z --stdin
git diff --exit-code
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git write-tree > "$out/candidate.tree"
run_browser candidate
[[ $(cat "$out/candidate.exit") == 0 ]] || status=1
jq -e '.stats.unexpected == 0 and .stats.expected == 1 and .stats.skipped == 0' "$out/candidate.json" || status=1
cd packages/dispatch
code=0
bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts \
  ./web/src/features/issue-page/IssuePresets.test.tsx \
  ./web/src/features/issue-page/slots/view-row.test.tsx \
  ./web/src/features/inbox/PaneDivider.test.tsx 2>&1 | tee "$out/units.log" || code=$?
printf '%d\n' "$code" > "$out/units.exit"
(( code == 0 )) || status=1
exit "$status"
