#!/usr/bin/env bash
# people-sweep-repeat.sh COUNT [GO TEST FLAG...]: the clean-ups' tests, many times
cd packages/envoy || exit 1
n=$1; shift
rc=0
go test -tags testhooks -count="$n" -timeout 20m "$@" -run '^(TestASweep|TestSweep|TestTheRefreshSweep|TestNoStoredRequestStopsTheSweep)' ./internal/cipher/oauthstore/ || rc=1
go test -tags testhooks -count="$n" -timeout 20m "$@" -run '^TestTheSweep' ./internal/cipher/oauth/ || rc=1
echo "SWEEP_REPEAT_EXIT $rc"
exit $rc
