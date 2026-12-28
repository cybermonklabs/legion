#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7723b7bb9940fb53160baed42a8158879c122b7c
git apply --cached --whitespace=nowarn "$inputs/source.patch"
git apply --whitespace=nowarn "$inputs/source.patch"
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = "${W4_EXPECTED_TREE:?}"
git diff --exit-code
cd packages/envoy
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
printf 'provider-control\t0\n' | tee "$out/stages.tsv"
status=0
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?}" go test -json -count=1 ./internal/dispatch/api -run "$re" > "$out/provider.json" || status=$?
scripts/database-skips.sh --report "$out/provider.json" --package "$package" "-run=$re" | tee "$out/provider.log" || status=$?
ended pass "$out/provider.json" | tee "$out/provider-passed-tests.txt"
test "$(cat "$out/provider-passed-tests.txt")" = "$expected" || status=1
printf 'provider\t%s\n' "$status" | tee -a "$out/stages.tsv"
exit "$status"
