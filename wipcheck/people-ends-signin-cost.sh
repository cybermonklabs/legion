#!/usr/bin/env bash
# people-ends-signin-cost.sh: what the question for an end costs a session's sign-in, at four distances to the login's database
set -uo pipefail
export GOMAXPROCS=8
cp wipcheck/people-ends-signin-cost.go.txt packages/envoy/cmd/cipherd/zz_signin_cost_test.go
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run '^TestZZSignInCost$' ./cmd/cipherd 2>&1 | grep -E 'COST|^ok|FAIL|panic|zz_|undefined|cannot'
printf 'ENDS_COST_EXIT %d\n' "${PIPESTATUS[0]}"
