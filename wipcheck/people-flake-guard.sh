#!/usr/bin/env bash
# people-flake-guard.sh: the guard of the broker's give-up with the repair, without a limit, and with the repair taken out; vet of the package in both build modes
set -uo pipefail
printf 'GUARD_HEAD %s\n' "$(git rev-parse HEAD)"
cd packages/envoy
go vet -tags testhooks ./cmd/cipherd; printf 'GUARD_VET_testhooks %d\n' "$?"
go vet ./cmd/cipherd; printf 'GUARD_VET_plain %d\n' "$?"
guard() { go test -tags testhooks -count=1 -v -run "^TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction$/^gives_a_token_request_at_the_test's_give-up_its_whole_time$" "$@" ./cmd/cipherd 2>&1 | grep -E '^(=== RUN|--- |ok|FAIL|PASS)|_test\.go:|\.go:[0-9]+:[0-9]+:'; }
printf 'GUARD_WITH_THE_REPAIR\n'; guard
printf 'GUARD_WITH_THE_REPAIR_AND_NO_LIMIT\n'; guard -timeout 0
f=cmd/cipherd/main_test.go
cp "$f" /tmp/main_test.go.kept
sed -i 's/clock\.DeadlineAt(end\.Add(wire\.OAuthDeadline), bounded)/clock.DeadlineAt(end.Add(0*wire.OAuthDeadline), bounded)/' "$f"
cmp -s "$f" /tmp/main_test.go.kept && echo 'GUARD_FAULT_NOT_PLANTED'
printf 'GUARD_WITHOUT_THE_REPAIR\n'; guard
cp /tmp/main_test.go.kept "$f"
