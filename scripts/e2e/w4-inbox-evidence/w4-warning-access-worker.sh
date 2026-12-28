#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = fef4b2d41155ab8e90fc4c3564760300a3237f17
for patch in source.patch navigation.patch priority-test.patch; do
  git apply --cached --whitespace=nowarn "$inputs/$patch"
  git apply --whitespace=nowarn "$inputs/$patch"
done
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = 23da26ce16b30abdf18941c890dc7dd63333bd63
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
cp "$inputs/warning.e2e.ts" e2e/w4-account-warning.e2e.ts
warning_status=0
DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
  PLAYWRIGHT_JSON_OUTPUT_FILE="$out/warning.json" \
  bun x --no-install playwright test -c e2e/playwright.config.ts \
    --workers=1 --retries=0 --reporter=line,json --output "$out/warning" \
    --project=chromium e2e/w4-account-warning.e2e.ts 2>&1 | tee "$out/warning.log" || warning_status=$?
printf 'warning\t%s\n' "$warning_status" | tee "$out/stages.tsv"

cd ../envoy
tests=(TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks
  TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks
  TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks
  TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees)
re=$(IFS='|'; printf '%s' "${tests[*]}")
re="^($re)$"
package=github.com/sjawhar/envoy/internal/dispatch/api
expected=$(printf '%s\n' "${tests[@]}" | LC_ALL=C sort)
ended() {
  jq -r --arg package "$package" --arg action "$1" \
    'select(.Package == $package and .Action == $action and .Test != null) | .Test' "$2" | LC_ALL=C sort
}
DISPATCH_TEST_DATABASE_URL='' go test -json -count=1 ./internal/dispatch/api -run "$re" > "$out/provider-without-db.json"
test "$(ended skip "$out/provider-without-db.json")" = "$expected"
if scripts/database-skips.sh --report "$out/provider-without-db.json" --package "$package" "-run=$re" > "$out/provider-without-db-control.log" 2>&1; then
  printf 'The no-database control incorrectly passed\n' >&2
  exit 1
fi
grep -Fx 'database_skips=UNKNOWN' "$out/provider-without-db-control.log"
grep -F "holds no test of $package that passed or failed" "$out/provider-without-db-control.log"
printf 'provider-control\t0\n' | tee -a "$out/stages.tsv"
provider_status=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -json -count=1 ./internal/dispatch/api -run "$re" > "$out/provider.json" || provider_status=$?
scripts/database-skips.sh --report "$out/provider.json" --package "$package" "-run=$re" | tee "$out/provider.log" || provider_status=$?
ended pass "$out/provider.json" | tee "$out/provider-passed-tests.txt"
test "$(cat "$out/provider-passed-tests.txt")" = "$expected" || provider_status=1
printf 'provider\t%s\n' "$provider_status" | tee -a "$out/stages.tsv"
((warning_status == 0)) || exit "$warning_status"
exit "$provider_status"
