#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
P="./internal/login/people ./internal/login/people/rights ./internal/cipher/logindb ./internal/cipher/ends ./internal/cipher/sessionlist"
printf 'F2_STEP2_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet $P ./cmd/cipherd; else go -C packages/envoy vet -tags "$tag" $P ./cmd/cipherd; fi
  rc=$?
  printf 'F2_STEP2_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 $P
rc=$?
printf 'F2_STEP2_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestAStartRefusesALoginDatabaseThatRecordsOtherMigrations|TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$' ./cmd/cipherd 2>&1 | grep -E '^ *--- |_test\.go:[0-9]+: |^(ok|FAIL|panic)'
rc=${PIPESTATUS[0]}
printf 'F2_STEP2_CALLER_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || bad=1
faults=$(cd packages/envoy/internal/login/people/testdata/mutants && ls nats-people-*.patch | sed 's/\.patch$//')
bash wipcheck/why.sh $faults
rc=$?
printf 'F2_STEP2_CONTROLS_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || bad=1
exit "$bad"
