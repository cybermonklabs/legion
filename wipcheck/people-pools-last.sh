#!/usr/bin/env bash
# people-pools-last.sh: vet in both build modes, the give-up's test, both tests of the refused settings, and what a failed test prints of its broker with and without errors
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
go vet -tags testhooks ./cmd/cipherd/; printf 'LAST_VET_testhooks %d\n' "$?"
go vet ./cmd/cipherd/; printf 'LAST_VET_plain %d\n' "$?"
go test -tags testhooks -count=1 -timeout 20m -v -run '^(TestATokenRequestAtTheTestsGiveUpHasItsWholeTimeInTheBroker|TestProductionBinariesRefuseTheTestTimeUnit|TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction)$' ./cmd/cipherd 2>&1 | tee /tmp/last.log | grep -aE '^(--- |ok|FAIL|PASS)|_test\.go:[0-9]+: want'; printf 'LAST_EXIT %d, passed %d\n' "${PIPESTATUS[0]}" "$(grep -acE '^ *--- PASS' /tmp/last.log)"
git apply internal/cipher/sessionpath/testdata/mutants/nats-session-path-login-pool-after-the-start.patch 2>/dev/null || ( cd ../.. && git apply packages/envoy/internal/cipher/sessionpath/testdata/mutants/nats-session-path-login-pool-after-the-start.patch ); git diff --stat | tail -n 1
for t in 'TestACopyOpensThePoolsOfASignInWholeOnlyForAHub/a-hub-before-its-first-sign-in'; do go test -tags testhooks -count=1 -timeout 20m -v -run "$t" ./cmd/cipherd 2>&1 | grep -aE -A2 '^ *--- |the errors that the broker|the first token' | cut -c1-300; done
