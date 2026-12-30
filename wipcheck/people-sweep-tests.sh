#!/usr/bin/env bash
# people-sweep-tests.sh: vet of oauthstore in both modes, its new tests with their times, every other test of it, and the hold's test of oauth
cd packages/envoy || exit 1
bad=0
go vet ./internal/cipher/oauthstore/ ./internal/cipher/oauth/ && go vet -tags testhooks ./internal/cipher/oauthstore/ ./internal/cipher/oauth/; rc=$?; echo "SWEEP_VET_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -v -run '^TestASweep' ./internal/cipher/oauthstore/ 2>&1 | grep -E "^ *--- |_test.go:|^ok|FAIL|panic"; rc=${PIPESTATUS[0]}; echo "SWEEP_NEW_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m ./internal/cipher/oauthstore/; rc=$?; echo "SWEEP_STORE_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go test -tags testhooks -count=1 -timeout 10m -v -run '^TestTheSweepKeeps' ./internal/cipher/oauth/ 2>&1 | grep -E "^ *--- |_test.go:|^ok|FAIL|panic"; rc=${PIPESTATUS[0]}; echo "SWEEP_HOLD_EXIT $rc"; [ "$rc" = 0 ] || bad=1
exit $bad
