#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/last; mkdir -p "$out"; bad=0
one() {
  (cd packages/envoy && go test -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/refs -run '^TestTheWorkOfAWriteGrowsWithItsListsAlone$' </dev/null) >"$out/$1.log" 2>&1; code=$?
  echo "VARIANT $1 exit=$code want=$2"; grep -aE 'handle [0-9]+ rows|^ *--- (FAIL|PASS)|the control|\.go:[0-9]+:[0-9]+:' "$out/$1.log" | cut -c1-230
  [[ $2 == pass && $code == 0 ]] || [[ $2 == fail && $code != 0 ]] || { echo "BAD: $1"; bad=1; }
}
test -z "$(gofmt -l packages/envoy/internal/dispatch/refs)" || { echo "BAD: gofmt"; bad=1; }
one repaired pass
git apply zz-work/untied.patch || { echo "BAD: patch"; exit 1; }
one untied fail
echo "LAST done, bad=$bad"; exit $bad
