#!/usr/bin/env bash
# people-ends-dispatch.sh: the files that Dispatch's own generators write for the two refusals of an ended caller, as a diff, and the tests that hold them
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'ENDS_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
T='go -C packages/envoy test -tags testhooks -count=1 -timeout 15m'
go -C packages/envoy run -tags testhooks ./cmd/dispatch openapi; report OPENAPI $?
$T -run 'TestEachCodeKeepsItsRenderedBytes' ./internal/dispatch/api/tests/rest -update-code-renderings 2>&1 | grep -v ' INFO ' | cut -c1-900; report RENDERINGS "${PIPESTATUS[0]}"
$T -run 'TestEachAPIRefusalKeepsItsBytes' ./internal/dispatch/api/tests/rest -updateRefusalGoldens 2>&1 | grep -vE ' INFO | WARN ' | cut -c1-900; report GOLDENS "${PIPESTATUS[0]}"
git add -A -N packages/contracts packages/envoy/internal/dispatch
printf 'ENDS_DIFF_BEGIN\n'; git diff -- packages/contracts packages/envoy/internal/dispatch; printf 'ENDS_DIFF_END\n'
go -C packages/envoy run ./cmd/dispatch openapi --check; report OPENAPI_CHECK $?
$T -p 4 ./internal/dispatch/api/apicode ./internal/dispatch/api/tests/access ${ENDS_ROUTES:-} ./internal/redact 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-900; report DISPATCH "${PIPESTATUS[0]}"
$T -run 'Refusal|Message|Code' ./internal/dispatch/api/tests/rest 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-900; report REST "${PIPESTATUS[0]}"
[ -z "${ENDS_ROUTES_RUN:-}" ] || { $T -v -run "$ENDS_ROUTES_RUN" ./internal/dispatch/api/tests/routes 2>&1 | grep -E "^--- |^ok|^FAIL|^panic|_test.go:[0-9]+:" | cut -c1-900; report ROUTES "${PIPESTATUS[0]}"; }
printf 'ENDS_DISPATCH_EXIT %d\n' "$bad"; exit "$bad"
