#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 74add55017c7fc4c4ccfd0375b2b00552d33bb89 ]]
git apply --cached "$RT_INPUTS/source.patch"
[[ $(git write-tree) == 0a44f30793f9f91c08c69b019940cea157f60f9e ]]
git apply --cached "$RT_INPUTS/reader.patch"
[[ $(git write-tree) == "$CANDIDATE_TREE" ]]
git diff --cached --no-renames --name-only --diff-filter=AM -z | git checkout-index -f -z --stdin
git diff --cached --no-renames --name-only --diff-filter=D -z | xargs -0r rm --
git diff --exit-code
git write-tree | tee "$out/app-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
cp "$RT_INPUTS/inbox-approval-after-press.e2e.ts" e2e/
cp "$RT_INPUTS/inbox-approval-after-press.e2e.ts" "$out/"
status=0
type_status=0
NODE_OPTIONS=--max-old-space-size=6144 bun x --no-install tsc -b web/tsconfig.app.json e2e/tsconfig.json --pretty false 2>&1 | tee "$out/types.log" || type_status=$?
printf '%d\n' "$type_status" > "$out/types.exit"
if (( type_status != 0 )); then status=$type_status; fi
unit_status=0
bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts \
  --test-name-pattern 'Approve hands the focus on once its write lands' \
  ./web/src/features/inbox/ReadingPane.test.tsx 2>&1 | tee "$out/ready-focus.log" || unit_status=$?
printf '%d\n' "$unit_status" > "$out/ready-focus.exit"
if (( unit_status != 0 )); then status=$unit_status; fi
browser_status=0
DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/after-press.json" \
  bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --reporter=line,json --output "$out/after-press" e2e/inbox-approval-after-press.e2e.ts \
  2>&1 | tee "$out/after-press.log" || browser_status=$?
printf '%d\n' "$browser_status" > "$out/after-press.exit"
if (( browser_status != 0 )); then status=$browser_status; fi
exit "$status"
