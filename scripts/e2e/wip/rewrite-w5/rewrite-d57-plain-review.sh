#!/usr/bin/env bash
set -euo pipefail

out=/work/out/rewrite-d57-public-plain
mkdir -p "$out"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}" || { echo 'UNKNOWN: expected only the isolated fixture'; exit 3; }
test "$(git rev-parse HEAD)" = 9cfd531a9788ef5fe31202c9890291a51169d6d4
git update-index --refresh
git diff --exit-code HEAD
git apply --index "$RT_INPUTS/rewrite-d57-plain-review.patch"
test "$(git write-tree)" = 3f48af0b8044ea78b08378217e2e0c7412c89d9b
git write-tree | tee "$out/candidate-tree.txt"
git diff --exit-code

/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.txt" 2>&1 || { cat "$out/install.txt"; exit 2; }
cd packages/dispatch
bun run build:contracts > "$out/contracts.txt" 2>&1 || { cat "$out/contracts.txt"; exit 3; }
bun run build:web:test > "$out/web.txt" 2>&1 || { cat "$out/web.txt"; exit 4; }

verdict=0
bun run test:web web/src/features/ask-body/useDraftReveal.test.ts web/src/api/model-draft.test.ts > "$out/unit.txt" 2>&1 || verdict=1
cat "$out/unit.txt"
runrows() {
  local name="$1" expected="$2" code=0
  shift 2
  env DISPATCH_TEST_REWRITE_PREPARE=off DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$out/$name.json" REWRITE_VIDEO=0 \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json \
    "$@" > "$out/$name.txt" 2>&1 || code=$?
  grep -E '(^ +[0-9]+ (passed|failed)|Error:|✓|✘)' "$out/$name.txt" || true
  if [[ -d e2e/test-results ]]; then cp -r e2e/test-results "$out/$name-results"; fi
  if ! jq -e --argjson n "$expected" '.stats.expected + .stats.unexpected == $n and .stats.expected > 0 and .stats.skipped == 0 and .stats.flaky == 0' "$out/$name.json"; then
    echo "UNKNOWN: incomplete inventory for $name"
    verdict=1
  fi
  printf 'RESULT %s %s\n' "$name" "$code"
  if [[ $code != 0 ]]; then verdict=1; fi
}

runrows plain 8 e2e/ask-card-rewrite-plain.e2e.ts e2e/ask-card-rewrite-w.e2e.ts
runrows instructions 8 e2e/ask-card-rewrite-instructions.e2e.ts -g 'Rewrite with instructions on the |r on the .* sends a Rewrite with no instructions'
exit "$verdict"
