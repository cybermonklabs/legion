set -euo pipefail
o=/work/out/rewrite-d57-receipt-browser
mkdir -p "$o"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}" || { echo 'UNKNOWN: no isolated fixture'; exit 3; }
test "$(git rev-parse HEAD)" = e1278f9cf6c1d768ee44d856d7074eb514cf9659
git update-index --refresh && git diff --exit-code HEAD
test "$(git write-tree)" = 94b7c6029695975ee6f7c7aea35afbf4adec1950
printf 'base tree '; git write-tree
git apply --index --include=packages/dispatch/e2e/ask-card-rewrite.e2e.ts "$RT_INPUTS/candidate.patch"
printf 'candidate tree '; git write-tree
test "$(git write-tree)" = aad3c2b4791b3b9ff78069baecb336605fd0412e
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$o/install.txt" 2>&1 || { cat "$o/install.txt"; exit 2; }
cd packages/dispatch
bun run build:contracts > "$o/contracts.txt" 2>&1 || { cat "$o/contracts.txt"; exit 3; }
bun run build:web:test > "$o/web.txt" 2>&1 || { cat "$o/web.txt"; exit 4; }
runrows() {
  local name="$1" project="$2" prepare="$3"; shift 3
  local code=0
  env DISPATCH_TEST_REWRITE_PREPARE="$prepare" DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_NAME="$o/$name.json" REWRITE_VIDEO="${CAPTURE:-0}" MODEL_AID_PRESSES=2 bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers=1 --retries=0 --reporter=list,json "$@" > "$o/$name.txt" 2>&1 || code=$?
  grep -E "(^ +[0-9]+ (passed|failed)|Error:|✓|✘)" "$o/$name.txt" || true
  if [[ -d e2e/test-results ]]; then cp -r e2e/test-results "$o/$name-results"; fi
  echo "RESULT $name $code"
  if [[ $code != 0 ]] || ! jq -e '.stats.expected > 0 and .stats.unexpected == 0 and .stats.skipped == 0' "$o/$name.json"; then verdict=1; fi
}
verdict=0
runrows main chromium off e2e/ask-card-rewrite.e2e.ts -g 'an identical decision Rewrite|a decision block.s rewrite is a new version|a rewrite that breaks what a rewrite keeps'
jq -e '.stats.expected == 3 and .stats.flaky == 0 and .stats.unexpected == 0 and .stats.skipped == 0' "$o/main.json" || verdict=1
exit "$verdict"
