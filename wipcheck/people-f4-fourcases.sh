#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
faults=(
  internal/login/people/testdata/mutants/nats-people-admission-reuses-old-view
  internal/cipher/natscallout/testdata/mutants/nats-people-contact-counted-by-auth-clock
  internal/cipher/natscallout/testdata/mutants/nats-people-contact-ends-public-authority
  internal/cipher/natscallout/testdata/mutants/nats-people-login-outlives-the-contact
  internal/login/people/testdata/mutants/nats-people-past-hold-refuses-for-good
  internal/login/people/testdata/mutants/nats-people-number-alone-repairs-restore
  internal/login/people/testdata/mutants/nats-people-pre-restore-answer
  internal/login/people/testdata/mutants/nats-people-preparation-finished-by-key
)
for fault in "${faults[@]}"; do
  git apply --check "packages/envoy/$fault.patch"
  rc=$?; [ "$rc" = 0 ] || { printf 'F4_CASES_APPLY %s EXIT %d\n' "$fault" "$rc"; exit "$rc"; }
done
printf 'F4_CASES_APPLY_EXIT 0\n'
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./internal/login/people ./cmd/cipherd
  rc=$?; printf 'F4_CASES_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
shown='^(=== NAME|--- |    --- |ok|FAIL|PASS|panic| +[a-z_]+_test\.go:[0-9]+: )'
run() {
  local name=$1 tests=$2 package=$3 log
  log=$(mktemp)
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run "^($tests)\$" "$package" >"$log" 2>&1
  local rc=$?
  grep -E "$shown" "$log" | grep -vE ' [<>] (POST|GET|PUT|[0-9]{3})' | cut -c1-400
  printf 'F4_CASES_%s_EXIT %d\n' "$name" "$rc"
  return "$rc"
}
failed=0
run RESTORE 'TestDispatchRestoreKeepsRemovalsUntilConfirmed' ./internal/login/people || failed=1
run LIVE 'TestOnlyOneCopyReadsAShorterList|TestDispatchContactBoundsDependentLogins|TestADependentLoginEndsWithTheContactWhateverTheAuthServicesClockSays|TestHoldLiftSurvivesCipherHistoryChange|TestEachRevisionOfAPreparationFinishesByItself' ./cmd/cipherd || failed=1
run SHARED 'TestAListEndsWithItsLoginWhateverTheAuthServicesClockSays|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut|TestAPreApplyAnswerIsCutAcrossTheFirstLook|TestFrozenLossAdmitsTheSameRequestedList|TestACutHasBegunOnceALookHasFoundItsRows|TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick' ./cmd/cipherd || failed=1
[ "$failed" = 0 ] || exit 1
bash wipcheck/why.sh "${faults[@]##*/}"
rc=$?; printf 'F4_CASES_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
