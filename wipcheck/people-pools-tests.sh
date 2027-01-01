#!/usr/bin/env bash
# people-pools-tests.sh: vet in both build modes, the first sign-in after a start ten times, the tests of a silent or missing database, and the faults on these lines
set -uo pipefail
export GOMAXPROCS=8
( cd packages/envoy
  go vet -tags testhooks ./cmd/cipherd/ ./internal/cipher/logindb/; printf 'POOLS_VET_testhooks %d\n' "$?"
  go vet ./cmd/cipherd/ ./internal/cipher/logindb/; printf 'POOLS_VET_plain %d\n' "$?"
  go test -tags testhooks ./cmd/cipherd/ -count=10 -timeout 20m -run 'TestACopyOpensThePoolsOfASignInWholeOnlyForAHub/a-hub-before-its-first-sign-in' -v 2>&1 | grep -aE '^\s*--- |^(ok|FAIL|PASS|panic)|_test\.go:[0-9]+: (the|a) ' | cut -c1-300; printf 'POOLS_FIRST_EXIT %d\n' "${PIPESTATUS[0]}"
  go test -tags testhooks ./cmd/cipherd/ -count=1 -timeout 20m -run '^(TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway|TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase|TestEachSilentConnectionToTheLoginsDatabaseRefusesOneSignInAtMost)$' -v 2>&1 | grep -aE '^\s*--- |^(ok|FAIL|PASS|panic)|_test\.go:[0-9]+: (the|a|with) ' | cut -c1-300; printf 'POOLS_SILENT_EXIT %d\n' "${PIPESTATUS[0]}"
  go test -tags testhooks ./internal/cipher/logindb/ -count=1 -timeout 20m -v 2>&1 | grep -aE '^--- |^(ok|FAIL|PASS|panic)' | cut -c1-200; printf 'POOLS_LOGINDB_EXIT %d\n' "${PIPESTATUS[0]}"
)
bash wipcheck/people-inboxes-faults.sh nats-session-path-login-pool-after-the-start nats-session-path-login-stop-pool-after-the-start nats-session-path-login-pool-for-every-copy nats-session-path-login-pool-sizes-not-set nats-session-path-no-hub-pool-for-the-paths nats-session-list-in-the-auth-services-database nats-session-list-no-hub-own-database nats-session-path-login-ready-with-unprepared-pools
