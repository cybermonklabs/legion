#!/usr/bin/env bash
# people-shared-6.sh: the tests of a sign-in's connections and trips, with one batch at once and with two
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
go vet ./cmd/cipherd/; printf 'SHARED_VET %d\n' "$?"
go vet -tags testhooks ./cmd/cipherd/; printf 'SHARED_VET_HOOKS %d\n' "$?"
for n in 1 2; do
  sed -i -E "s/^const batchesAtOnce = [0-9]+/const batchesAtOnce = $n/" internal/cipher/logindb/writes.go
  go test -tags testhooks -count=1 -timeout 8m -v -run '^(TestACopyOpensThePoolsOfASignInWholeOnlyForAHub|TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase|TestEachSilentConnectionToTheLoginsDatabaseRefusesOneSignInAtMost)$' ./cmd/cipherd/ > /tmp/broker.log 2>&1
  printf 'SHARED_BATCHES %d EXIT %d\n' "$n" "$?"
  grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/broker.log | cut -c1-300 | head -n 40
done
echo SHARED_DONE
