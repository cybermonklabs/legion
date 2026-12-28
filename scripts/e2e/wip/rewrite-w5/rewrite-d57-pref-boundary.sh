#!/usr/bin/env bash
set -euo pipefail

out=/work/out/rewrite-d57
mkdir -p "$out"
test -n "${DISPATCH_TEST_DATABASE_URL:-}" && test -z "${DISPATCH_REWRITE_DEFINE_MODEL_KIND:-}${DISPATCH_E2E_MODELS:-}${PLAYWRIGHT_BASE_URL:-}" || { echo 'UNKNOWN: expected only the isolated fixture'; exit 3; }
test "$(git rev-parse HEAD)" = b626939c4e479c5441df10ef4b2fa103f77c555e
git update-index --refresh
git diff --exit-code HEAD
test "$(git write-tree)" = a0dd14923d72cb0fdc3c2ff1d70e92a83e1cd6db
gzip -dc "$RT_INPUTS/shared55.patch.gz" > "$out/shared55.patch"
git apply --index "$out/shared55.patch"
test "$(git write-tree)" = cbf62ddebaf2acf81bdd0f151a2ec96bab178963
git apply --index "$RT_INPUTS/caller55.patch"
test "$(git write-tree)" = 584cf49be3155294bef2cfdf412ef6bc982e5e74
git apply --index "$RT_INPUTS/rewrite-d57-browser.patch"
test "$(git write-tree)" = 27c01f8cd9d216dbd2748cfc958f4d559dbdaadc
git apply --index "$RT_INPUTS/rewrite-d57-reduced-v2.patch"
test "$(git write-tree)" = c4dcaa1b974046457211957f7e0f177664eb66e9
git apply --index "$RT_INPUTS/rewrite-d57-reduced-margin.patch"
test "$(git write-tree)" = 701f1880a9ce3226c55174afb82db030890659b2
git apply --index "$RT_INPUTS/rewrite-d57-moving-pref.patch"
test "$(git write-tree)" = d454010c22f86fbb6035a8ae30f2fc49a50735a4
git apply --index "$RT_INPUTS/rewrite-d57-pref-boundary.patch"
test "$(git write-tree)" = aa7c8c0ef0c6621023764457454640bb56be9e07
git write-tree | tee "$out/candidate-tree.txt"
git diff --exit-code
rm "$out/shared55.patch"

/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.txt" 2>&1 || { cat "$out/install.txt"; exit 2; }
cd packages/dispatch
bun run build:contracts > "$out/contracts.txt" 2>&1 || { cat "$out/contracts.txt"; exit 3; }
bun run build:web:test > "$out/web.txt" 2>&1 || { cat "$out/web.txt"; exit 4; }

verdict=0
runrows() {
  local name="$1" prepare="$2" expected="$3" code=0
  shift 3
  env DISPATCH_TEST_REWRITE_PREPARE="$prepare" DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$out/$name.json" REWRITE_VIDEO=0 MODEL_AID_PRESSES=2 \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list,json \
    "$@" > "$out/$name.txt" 2>&1 || code=$?
  grep -E '(^ +[0-9]+ (passed|failed)|Error:|✓|✘)' "$out/$name.txt" || true
  if [[ -d e2e/test-results ]]; then cp -r e2e/test-results "$out/$name-results"; fi
  if ! jq -e --argjson n "$expected" '.stats.expected + .stats.unexpected == $n and .stats.skipped == 0 and .stats.flaky == 0' "$out/$name.json"; then
    echo "UNKNOWN: incomplete inventory for $name"; verdict=1
  fi
  printf 'RESULT %s %s\n' "$name" "$code"
  if [[ $code != 0 ]]; then verdict=1; fi
}

runrows pref-boundary off 1 e2e/ask-card-rewrite-place.e2e.ts -g "turning reduced motion on stops a measured height change$"
exit "$verdict"
