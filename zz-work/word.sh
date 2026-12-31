#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/word; mkdir -p "$out"; bad=0
one() {
  local name=$1 want=$2 code; git checkout -q -- packages
  [[ -z ${3:-} ]] || git apply "zz-work/$3.patch" || { echo "BAD: $3 does not apply"; bad=1; return; }
  (cd packages/envoy && go test -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/refs -run '^TestTheWorkOfAWriteGrowsWithItsListsAlone$' </dev/null) >"$out/$name.log" 2>&1; code=$?
  echo "VARIANT $name exit=$code want=$want"; grep -aE 'handle [0-9]+ rows|^ *--- (FAIL|PASS)|the control|\.go:[0-9]+:[0-9]+:' "$out/$name.log" | cut -c1-230
  [[ $want == pass && $code == 0 ]] || [[ $want == fail && $code != 0 ]] || { echo "BAD: $name"; bad=1; }
}
one repaired pass
one untied fail untied
one positions fail positions
git checkout -q -- packages; cd packages/envoy
test -z "$(gofmt -l internal/dispatch/refs internal/dispatch/docs)" || { echo "BAD: gofmt"; bad=1; }
go vet -tags testhooks ./internal/dispatch/refs ./internal/dispatch/docs || { echo "BAD: tagged vet"; bad=1; }
go vet ./internal/dispatch/refs ./internal/dispatch/docs || { echo "BAD: untagged vet"; bad=1; }
echo "VETS done, bad=$bad"
go test -tags testhooks -count=1 -timeout 2400s ./internal/dispatch/refs </dev/null >"$out/refs.log" 2>&1 || { echo "BAD: refs"; bad=1; }
grep -aE '^(--- FAIL|FAIL|ok|panic)|^    --- FAIL' "$out/refs.log" | cut -c1-200
echo "WORD done, bad=$bad"; exit $bad
