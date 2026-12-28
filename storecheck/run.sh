#!/usr/bin/env bash
# the live tests of the login's own database as they are, then each control of this directory with the test that has to see it
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; unset NO_PROXY no_proxy
go vet ./cmd/cipherd ./internal/cipher/logindb ./internal/cipher/natshold ./internal/cipher/sessionpath ./internal/cipher/store/storetest; echo "=== vet rc=$?"
go vet -tags testhooks ./cmd/cipherd ./internal/cipher/logindb; echo "=== vet testhooks rc=$?"
run() { go test -count=1 -timeout "$3" -v -run "$2" ./cmd/cipherd >"/tmp/$1.log" 2>&1; rc=$?
  grep -E '^ *--- (PASS|FAIL|SKIP)|^(FAIL|ok|panic)|cannot use|undefined' "/tmp/$1.log"
  [ "$rc" = 0 ] || grep -E '_test.go:[0-9]+: [^>]' "/tmp/$1.log" | grep -vE 'hold_compiled_test.go|revocation_bound_live_test.go' | cut -c1-500 | tail -60
  echo "=== CASE $1 rc=$rc"; }
if [ "${1:-all}" != controls ]; then
  run none '^(Test.*Login.*|TestAStart.*|TestTheAuthServiceStarts.*|TestACopyWithoutItsHub.*|TestEveryUse.*|TestAFirstConnectionThat.*|TestAnOutage.*|TestOneSlowRead.*|TestABrokerWithoutAHub.*|TestACallerThatHangsUp.*|TestTheCensusOf.*|TestLogUnusable.*|TestTheStoredSessionCensus.*|TestCountUnusable.*|TestTheCountOfReads.*|TestAStoredPath.*|TestADispatchThat.*|Test.*Versions.*|Test.*Hold.*|Test.*Audience.*|Test.*Metric.*)$' 15m
fi
while read -r name test; do
  echo "=== CONTROL $name -> $test"
  patch -d "$root" -p1 --no-backup-if-mismatch <"$here/$name.patch" || { echo "CONTROL $name: DOES NOT APPLY"; continue; }
  run "$name" "$test" 100s
  patch -d "$root" -p1 -R --no-backup-if-mismatch <"$here/$name.patch" >/dev/null || { echo "CONTROL $name: NOT TAKEN BACK"; exit 1; }
done <<'L'
silent-connection-waited-for ^TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong$
path-of-a-token-read-for-3-seconds ^TestAnOutageOfTheLoginsDatabaseShowsInTheCountOfItsReads$/^hangs$
no-count-until-the-key-is-there ^TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway$/^alone$
no-count-of-the-stop-until-the-key-is-there ^TestTheAuthServiceStartsWhileTheLoginsDatabaseIsAway$/^with-the-stop-read$
no-series-without-a-hub ^TestABrokerWithoutAHubCountsThePathsThatItReadsForTokens$
census-waits-for-the-login ^TestTheCensusOfTheBrokersOwnTablesDoesNotWaitForTheLoginsDatabase$
ok-only-where-the-sign-in-is-let-in ^TestOneSlowReadCountsBesideThoseThatAreAnswered$
count-at-the-hub-alone ^TestAnOutageOfTheLoginsDatabaseShowsInTheCountOfItsReads$/^refuses$
count-at-the-old-address ^TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames$
paths-at-the-old-address ^TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames$
failed-judgement-as-no-answer ^TestADispatchThatDoesNotAnswerIsNoFailedReadOfADatabase$
stop-read-at-the-old-address ^TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames$
L
