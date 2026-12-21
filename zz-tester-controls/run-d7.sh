#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): D7's test and D1's test at this head against a server built at the
# merge base, then on this head with the /api/v1 waiting count's 404 put back, then D7's test at
# cc6b0529 against its own base 9ad0c45d.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
C=$root/zz-tester-controls
B=${RT_SECOND_ROOT:?}
out=/work/d7
mkdir -p "$out"
build_server() { (cd "$1/packages/envoy" && GOWORK=off go build -o "$2" ./cmd/dispatch) >"$2.build.log" 2>&1 || echo "BUILD_FAILED $2"; }
run() { # name dir base regex
  (cd "$2/packages/envoy" && DISPATCH_BASE_SERVER=$3 GOWORK=off go test -count=1 -v -timeout 40m -run "$4" ./cmd/dispatch ./internal/dispatch/api) >"$out/$1.log" 2>&1
  echo "RUN $1: go test exit $?"
  grep -E '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|^# |cannot |undefined' "$out/$1.log" | head -24
  grep -E '^\s+[a-z_0-9]+_test\.go:[0-9]+: ' "$out/$1.log" | grep -vE 'storetest:' | head -10 | cut -c1-320
}
re='^(TestTheSharedV1ReadsAnswerTheBaseBytes|TestTheV1ProjectWaitingCountAnswersAProjectItsCallerMayNotSee)$'
build_server "$B" "$out/base-a181-dispatch"
run head "$root" "$out/base-a181-dispatch" "$re"
git -C "$root" apply "$C/v1-waiting-count-404.patch" && echo "CONTROL v1-waiting-count-404: $(git -C "$root" diff --stat -- packages/envoy | tail -1)"
run head-404 "$root" "$out/base-a181-dispatch" "$re"
git -C "$root" checkout -q -- packages/envoy
cc6b=cc6b052944c294d134758af485b52634773730ab b9ad=9ad0c45d0a3bc17c9fd553a187900a34064dd2e9
git -C "$root" fetch -q --depth 1 origin "$cc6b" "$b9ad" || echo "FETCH_FAILED"
for c in "$cc6b" "$b9ad"; do mkdir -p "/work/t-$c" && git -C "$root" archive "$c" packages/envoy | tar -x -C "/work/t-$c"; done
build_server "/work/t-$b9ad" "$out/base-9ad0-dispatch"
cp -- "$root/packages/envoy/cmd/dispatch/v1_bytes_built_test.go" "/work/t-$cc6b/packages/envoy/cmd/dispatch/"
run cc6b "/work/t-$cc6b" "$out/base-9ad0-dispatch" '^TestTheSharedV1ReadsAnswerTheBaseBytes$'
