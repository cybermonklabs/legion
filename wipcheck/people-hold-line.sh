#!/usr/bin/env bash
# people-hold-line.sh FAULT...: vet of the api and of cmd/cipherd in both build modes, the tests of the log line of a changed stop once and again, the api's whole package, the live row, and the named faults
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'LINE_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
show() { grep -E '^\s*--- |^(ok|FAIL|panic|#)|_test\.go:[0-9]+: |^(INFO|want)' "$1" | grep -vE '> (CONNECT|GET|POST|PUT)|< ' | cut -c1-600 | tail -60; }
printf 'LINE_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./internal/cipher/api/ ./cmd/cipherd/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./internal/cipher/api/ ./cmd/cipherd/; report VET_testhooks $?
N='^(TestTheLogHasALineForEachStoredChangeOfTheHold|TestAChangeThatTheHoldDoesNotTakeLeavesNoLine|TestAChangeOfTheHoldThatIsNotCommittedLeavesNoLine|TestAStoredChangeThatALaterOneOvertookHasItsLine)$'
o=$(mktemp)
go -C packages/envoy test -count=1 -v -timeout 3m -run "$N" ./internal/cipher/api/ > "$o" 2>&1; rc=$?; show "$o"; report FIRST "$rc"
if [ "$rc" = 0 ]; then
  go -C packages/envoy test -count=10 -timeout 8m -run "$N" ./internal/cipher/api/ > "$o" 2>&1; rc=$?; show "$o"; report TEN "$rc"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./internal/cipher/api/ > "$o" 2>&1; rc=$?; show "$o"; report API_WHOLE "$rc"
  go -C packages/envoy test -tags testhooks -count=5 -timeout 8m -run '^TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames$' ./cmd/cipherd/ > "$o" 2>&1; rc=$?; show "$o"; report LIVE "$rc"
  bash wipcheck/people-restore-why.sh "$@"; report FAULTS $?
fi
printf 'LINE_EXIT %d\n' "$bad"; exit "$bad"
