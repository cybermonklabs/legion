#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = fef4b2d41155ab8e90fc4c3564760300a3237f17
for patch in source.patch navigation.patch priority-test.patch; do
  git apply --cached --whitespace=nowarn "$inputs/$patch"
  git apply --whitespace=nowarn "$inputs/$patch"
  git write-tree | tee -a "$out/trees.txt"
done
test "$(git write-tree)" = 23da26ce16b30abdf18941c890dc7dd63333bd63
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test

run() {
  local name=$1
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log"
}

status=0
priority_status=0
run priority --project=chromium --project=iphone e2e/inbox-priority-rank.e2e.ts e2e/list-parts.e2e.ts \
  -g 'Priority rank follows|the Inbox priority tooltip' || priority_status=$?
printf 'priority\t%s\n' "$priority_status" | tee "$out/stages.tsv"
((priority_status == 0)) || status=$priority_status

cp "$inputs/warning.e2e.ts" e2e/w4-account-warning.e2e.ts
warning_status=0
run warning --project=chromium e2e/w4-account-warning.e2e.ts || warning_status=$?
printf 'warning\t%s\n' "$warning_status" | tee -a "$out/stages.tsv"
((warning_status == 0)) || status=$warning_status

cd ../envoy
cases='^(TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks|TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks|TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks|TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees)$'
package=github.com/sjawhar/envoy/internal/dispatch/api
DISPATCH_TEST_DATABASE_URL='' go test -json -count=1 ./internal/dispatch/api -run "$cases" > "$out/provider-without-db.json"
if scripts/database-skips.sh --report "$out/provider-without-db.json" --package "$package" --run="$cases" > "$out/provider-without-db-control.log" 2>&1; then
  printf 'The no-database control incorrectly passed\n' >&2
  exit 1
fi
for case_name in TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees; do
  grep -F "$case_name" "$out/provider-without-db-control.log"
done
provider_status=0
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -json -count=1 ./internal/dispatch/api -run "$cases" > "$out/provider.json" || provider_status=$?
scripts/database-skips.sh --report "$out/provider.json" --package "$package" --run="$cases" | tee "$out/provider.log" || provider_status=$?
printf 'provider\t%s\n' "$provider_status" | tee -a "$out/stages.tsv"
((provider_status == 0)) || status=$provider_status
exit "$status"
