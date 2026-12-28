#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == e696b8192ce5fd5a475a1ca12a6879690c33a14e ]]
[[ $(git write-tree) == 4aae95aeec30f2d3d76a3bf366598cdf6e93ef81 ]]
git write-tree | tee "$out/app-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
cp "$RT_INPUTS/inbox-idle-snooze-fold.e2e.ts" e2e/
cp "$RT_INPUTS/inbox-idle-snooze-fold.e2e.ts" "$out/"
code=0
DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/idle-snooze.json" \
  bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --reporter=line,json --output "$out/idle-snooze" e2e/inbox-idle-snooze-fold.e2e.ts \
  2>&1 | tee "$out/idle-snooze.log" || code=$?
printf '%d\n' "$code" > "$out/idle-snooze.exit"
exit "$code"
