#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = "${W4_EXPECTED_RELEASE:?}"
printf 'commit\t%s\ntree\t%s\n' "$(git rev-parse HEAD)" "$(git rev-parse HEAD^{tree})" | tee "$out/source.tsv"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
cp "$inputs/release-thread.e2e.ts" e2e/w4-release-thread.e2e.ts
status=0
DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
  PLAYWRIGHT_JSON_OUTPUT_FILE="$out/release-thread.json" \
  bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/thread" --project=chromium e2e/w4-release-thread.e2e.ts \
    2>&1 | tee "$out/release-thread.log" || status=$?
printf 'release-thread\t%s\n' "$status" | tee "$out/stages.tsv"
jq -e '(.stats.expected + .stats.unexpected) == 1 and .stats.flaky == 0 and .stats.skipped == 0' "$out/release-thread.json"
exit "$status"
