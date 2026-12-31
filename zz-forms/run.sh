#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/forms; mkdir -p "$out"; bad=0
one() {
  local name=$1 pattern=$2 want=$3 code; shift 3
  git checkout -q -- packages
  for patch in "$@"; do git apply "zz-forms/$patch.patch" || { echo "BAD: $name: $patch does not apply"; bad=1; return; }; done
  (cd packages/envoy && go test -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/refs -run "$pattern" </dev/null) >"$out/$name.log" 2>&1; code=$?
  echo "VARIANT $name exit=$code want=$want"
  grep -aE 'HANDLED|links make this statement|^ *--- (FAIL|PASS)|the control|\.go:[0-9]+:[0-9]+:|sends [0-9]+ statements|^panic:' "$out/$name.log" | cut -c1-260
  [[ $want == any ]] || [[ $want == pass && $code == 0 ]] || [[ $want == fail && $code != 0 ]] || { echo "BAD: $name ended with $code, want $want"; bad=1; }
}
guard='^TestTheWorkOfALongWriteGrowsWithItsListsNotTheirProduct$'
index='^TestTheWorkOfALongWriteGrowsWithItsListsNotTheirProduct$/^the_index_of'
one today "$guard" pass
one plain "$guard" any plain
one left "$guard" any left
one main "$guard" fail main
one today-one-target "$index" any same
one plain-one-target "$index" any same plain
for name in today plain left today-one-target plain-one-target; do
  echo "OUTLINE $name"; grep -aE -A14 'HANDLED .*(with p as|delete from comment)|HANDLED .*with e' "$out/$name.log" | grep -avE '^--$|=== ' | cut -c1-200 | head -120
done
cd packages/envoy && git checkout -q -- . && test -z "$(gofmt -l internal/dispatch/refs)" && go vet -tags testhooks ./internal/dispatch/refs || { echo "BAD: gofmt or vet"; bad=1; }
echo "FORMS done, bad=$bad"; exit $bad
