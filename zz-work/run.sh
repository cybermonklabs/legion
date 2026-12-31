#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/work; mkdir -p "$out"; bad=0
one() {
  local name=$1 want=$2 code; shift 2
  git checkout -q -- packages
  for patch in "$@"; do git apply "zz-work/$patch.patch" || { echo "BAD: $name: $patch does not apply"; bad=1; return; }; done
  (cd packages/envoy && go test -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/refs -run '^TestTheWorkOfAWriteGrowsWithItsListsAlone$' </dev/null) >"$out/$name.log" 2>&1; code=$?
  echo "VARIANT $name exit=$code want=$want"
  grep -aE 'links make this statement|^ *--- (FAIL|PASS)|the control|\.go:[0-9]+:[0-9]+:|statements that take a list|have statistics|^panic:' "$out/$name.log" | cut -c1-230
  grep -aA3 'links make this statement' "$out/$name.log" | grep -aE '^ +(with|delete|update|insert|left)' | sort | uniq -c | cut -c1-150
  [[ $want == any ]] || [[ $want == pass && $code == 0 ]] || [[ $want == fail && $code != 0 ]] || { echo "BAD: $name ended with $code, want $want"; bad=1; }
}
one repaired pass
one before fail before
one equal fail equal
one plain fail plain
one sizes any sizes
git checkout -q -- packages; cd packages/envoy
echo "SIZES"; awk '/=== NAME|--- (PASS|FAIL)|=== RUN/ {next} {print}' "$out/sizes.log" | grep -aE 'force_.*(: [0-9]+ rows| handle [0-9]+ rows)' | wc -l
grep -aE '^ *--- (PASS|FAIL)' "$out/sizes.log" | cut -c1-140
test -z "$(gofmt -l internal/dispatch/refs internal/dispatch/docs)" || { echo "BAD: gofmt"; bad=1; }
go vet -tags testhooks ./internal/dispatch/refs ./internal/dispatch/docs || { echo "BAD: vet"; bad=1; }
go vet ./internal/dispatch/refs || { echo "BAD: untagged vet"; bad=1; }
go test -tags testhooks -count=1 -timeout 2400s ./internal/dispatch/refs </dev/null >"$out/refs.log" 2>&1 || { echo "BAD: refs"; bad=1; }
grep -aE '^(--- FAIL|FAIL|ok|panic)|^    --- FAIL' "$out/refs.log" | cut -c1-200
go test -tags testhooks -count=1 -timeout 2400s ./internal/dispatch/docs -run '^(TestAPersonsRemovalOfAnAnsweredAskTakesTheStoreLockOrder|TestEveryDocsStoreWriterTakesTheStoreLockOrder|TestEverySettlementWriterTakesTheStoreLockOrder|TestTheDecisionsStepsWritersTakeTheStoreLockOrder)$' -v </dev/null >"$out/locks.log" 2>&1 || { echo "BAD: locks"; bad=1; grep -aE '_test.go:[0-9]+:' "$out/locks.log" | tail -n 12 | cut -c1-400; }
grep -aE '^(--- |FAIL|ok|panic)' "$out/locks.log" | cut -c1-200
echo "WORK done, bad=$bad"; exit $bad
