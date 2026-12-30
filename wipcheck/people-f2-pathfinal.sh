#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F2_PATH_FINAL_HEAD %s\n' "$(git rev-parse HEAD)"
packages=(./internal/login/people ./internal/login/people/rights ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/logindb ./internal/cipher/ends)
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet "${packages[@]}" ./cmd/cipherd; else go -C packages/envoy vet -tags "$tag" "${packages[@]}" ./cmd/cipherd; fi
  rc=$?
  printf 'F2_PATH_FINAL_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 "${packages[@]}"
rc=$?
printf 'F2_PATH_FINAL_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestEveryUseOfTheLoginsTablesIsInTheDatabaseThatItsSettingNames|TestAStartRefusesALoginDatabaseThatRecordsOtherMigrations|TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$' ./cmd/cipherd
rc=$?
printf 'F2_PATH_FINAL_CALLERS_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-session-path-change-with-an-unknown-word-read nats-session-path-no-row-is-new nats-session-path-number-counted-from-the-path nats-session-path-number-only-beside-a-row nats-session-path-number-read-after-the-path nats-session-path-replaced-session-read-after-the-number nats-session-path-read-waits-for-the-disk nats-session-path-no-write-waits-for-the-disk nats-session-path-change-waits-for-no-disk
rc=$?
printf 'F2_PATH_FINAL_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
