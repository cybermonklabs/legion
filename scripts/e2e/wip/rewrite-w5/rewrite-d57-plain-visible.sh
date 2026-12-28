#!/usr/bin/env bash
set -euo pipefail

out=/work/out/rewrite-d57-plain-visible
mkdir -p "$out"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}"
test "$(git rev-parse HEAD)" = 0272ccf4c4b8927ad03886c23fbd20cb5981e10e
git update-index --refresh
git diff --exit-code HEAD
test "$(git write-tree)" = 3f48af0b8044ea78b08378217e2e0c7412c89d9b
git apply --index "$RT_INPUTS/proof.patch"
test "$(git write-tree)" = 19c1aee41503354b575ed109c42e12544e9323b9
git write-tree | tee "$out/candidate-tree.txt"
git diff --exit-code

/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.txt" 2>&1 || { cat "$out/install.txt"; exit 2; }
cd packages/dispatch
bun run build:contracts > "$out/contracts.txt" 2>&1 || { cat "$out/contracts.txt"; exit 3; }
bun run build:web:test > "$out/web.txt" 2>&1 || { cat "$out/web.txt"; exit 4; }

verdict=0
bun run test:web web/src/features/inbox/AskCard.rewrite-draft.test.tsx > "$out/unit.txt" 2>&1 || verdict=1
cat "$out/unit.txt"

runrows() {
  local name="$1" project="$2" expected="$3" code=0
  shift 3
  env DISPATCH_TEST_REWRITE_PREPARE=off DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$out/$name.json" REWRITE_VIDEO=0 \
    bunx playwright test --config e2e/playwright.config.ts --project="$project" --workers=1 --retries=0 --reporter=list,json \
    "$@" > "$out/$name.txt" 2>&1 || code=$?
  grep -E '(^ +[0-9]+ (passed|failed)|Error:|✓|✘)' "$out/$name.txt" || true
  if [[ -d e2e/test-results ]]; then cp -r e2e/test-results "$out/$name-results"; fi
  jq -e --argjson count "$expected" '.stats.expected == $count and .stats.unexpected == 0 and .stats.skipped == 0 and .stats.flaky == 0' "$out/$name.json" || verdict=1
  printf 'RESULT %s %s\n' "$name" "$code"
  if [[ $code != 0 ]]; then verdict=1; fi
}

runrows visible chromium 2 e2e/ask-card-rewrite-plain.e2e.ts -g 'a plain card keeps its question in place through a Rewrite:'
runrows desktop-extra chromium 3 e2e/ask-card-rewrite-instructions.e2e.ts -g 'an approval request.s menu|the keys typed after a move|tooltip naming the rule'
runrows iphone iphone 13 e2e/ask-card-rewrite-instructions.e2e.ts
runrows webkit-iphone webkit-iphone 2 e2e/ask-card-rewrite-instructions.e2e.ts
exit "$verdict"
