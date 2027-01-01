#!/usr/bin/env bash
# people-sweep-repeat.sh COUNT [GO TEST FLAG...]: the tests of the clean-ups and of a sign-in's reads, many times
cd packages/envoy || exit 1
n=$1; shift
rc=0
go test -tags testhooks -count="$n" -timeout 30m "$@" -run '^(TestASweep|TestSweep|TestTheRefreshSweep|TestNoStoredRequestStopsTheSweep|TestAFailedDelete|TestARead)' ./internal/cipher/oauthstore/ || rc=1
go test -tags testhooks -count="$n" -timeout 30m "$@" -run '^TestTheSweep' ./internal/cipher/oauth/ || rc=1
go test -tags testhooks -count="$n" -timeout 30m "$@" -run '^(TestASignInFindsItsRows|TestATokenOfACopy|TestACleanUpOf)' ./internal/cipher/logindb/ || rc=1
go test -tags testhooks -count="$n" -timeout 30m "$@" -run 'Sweep|CleanUp' ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ || rc=1
echo "SWEEP_REPEAT_EXIT $rc"
exit $rc
