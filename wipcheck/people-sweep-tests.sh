#!/usr/bin/env bash
# people-sweep-tests.sh: vet of oauthstore in both modes, its new tests with their times, every other test of it, and the hold's test of oauth
cd packages/envoy || exit 1
bad=0
go vet ./internal/cipher/oauthstore/ ./internal/cipher/oauth/ ./internal/cipher/logindb/ ./internal/cipher/store/... ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ && go vet -tags testhooks ./internal/cipher/oauthstore/ ./internal/cipher/oauth/ ./internal/cipher/logindb/ ./internal/cipher/store/... ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/; rc=$?; echo "SWEEP_VET_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -v -run '^(TestASweep|TestAFailedDelete|TestARead)' ./internal/cipher/oauthstore/ 2>&1 | grep -E "^ *--- |_test.go:|^ok|FAIL|panic"; rc=${PIPESTATUS[0]}; echo "SWEEP_NEW_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m ./internal/cipher/oauthstore/; rc=$?; echo "SWEEP_STORE_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -v -run '^TestTheSweepKeeps' ./internal/cipher/oauth/ 2>&1 | grep -E "^ *--- |_test.go:|^ok|FAIL|panic"; rc=${PIPESTATUS[0]}; echo "SWEEP_HOLD_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -v -run '^(TestASignInFindsItsRows|TestATokenOfACopy|TestACleanUpOf)' ./internal/cipher/logindb/ 2>&1 | grep -vE "^=== |^\s*$"; rc=${PIPESTATUS[0]}; echo "SWEEP_SIGN_IN_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m ./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ ./internal/cipher/store/...; rc=$?; echo "SWEEP_LOGIN_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -run 'Batch|Introspect|TokensGet' ./internal/cipher/oauth/ ./internal/cipher/api/; rc=$?; echo "SWEEP_BATCH_EXIT $rc"; [ "$rc" = 0 ] || bad=1
exit $bad
