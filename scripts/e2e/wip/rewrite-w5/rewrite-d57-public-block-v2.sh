#!/usr/bin/env bash
set -euo pipefail

out=/work/out/rewrite-d57-public-block-v2
mkdir -p "$out"
read -r base candidate expected < "$RT_INPUTS/source.txt"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}"
test "$(git rev-parse HEAD)" = "$base"
git update-index --refresh
git diff --exit-code HEAD
git apply --index "$RT_INPUTS/public-block.patch"
test "$(git write-tree)" = "$candidate"
git write-tree | tee "$out/candidate-tree.txt"
git diff --exit-code

/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.txt" 2>&1 || { cat "$out/install.txt"; exit 2; }
cd packages/dispatch
bun run build:contracts > "$out/contracts.txt" 2>&1 || { cat "$out/contracts.txt"; exit 3; }
bun run build:web:test > "$out/web.txt" 2>&1 || { cat "$out/web.txt"; exit 4; }

verdict=0
bun run test:web web/src/features/ask-body/useDraftReveal.test.ts web/src/features/ask-body/block-question.test.tsx web/src/api/model-draft.test.ts web/src/features/inbox/AskCard.rewrite-draft.test.tsx > "$out/unit.txt" 2>&1 || verdict=1
cat "$out/unit.txt"
env DISPATCH_TEST_REWRITE_PREPARE=off DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  PLAYWRIGHT_JSON_OUTPUT_NAME="$out/motion.json" REWRITE_VIDEO=0 \
  bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json \
  e2e/ask-card-rewrite-place.e2e.ts > "$out/motion.txt" 2>&1 || verdict=1
cat "$out/motion.txt"
if [[ -d e2e/test-results ]]; then cp -r e2e/test-results "$out/motion-results"; fi
jq -e --argjson count "$expected" '.stats.expected == $count and .stats.expected > 0 and .stats.unexpected == 0 and .stats.skipped == 0 and .stats.flaky == 0' "$out/motion.json" || verdict=1

PLAYWRIGHT_JSON_OUTPUT_NAME="$out/contract.json" DISPATCH_TEST_REWRITE_PREPARE=off DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin REWRITE_VIDEO=0 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json e2e/ask-card-rewrite.e2e.ts -g "Rewrite on the decision block rewrites|a decision block shows the draft where its text stands" > "$out/contract.txt" 2>&1 || verdict=1
cat "$out/contract.txt"
jq -e '.stats.expected == 2 and .stats.unexpected == 0 and .stats.skipped == 0 and .stats.flaky == 0' "$out/contract.json" || verdict=1
exit "$verdict"
