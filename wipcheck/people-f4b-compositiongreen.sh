#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./cmd/cipherd
  rc=$?; printf 'F4B_COMPOSITION_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
selected='^(TestTheBinaryFollowsDispatchWithTheCutOffAndOnlyWithKeys|TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick|TestACutHasBegunOnceALookHasFoundItsRows|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 120s -json -run "$selected" ./cmd/cipherd | tee "$TMPDIR/people-f4b-composition.json"
rc=${PIPESTATUS[0]}; printf 'F4B_COMPOSITION_TEST_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4b-composition.json" --package github.com/sjawhar/envoy/cmd/cipherd "-run=$selected"
rc=$?; printf 'F4B_COMPOSITION_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-composition-without-keys nats-people-composition-stops-with-cut-off nats-people-composition-losses-unwired nats-people-composition-starts-without-look nats-people-composition-waits-for-tick
rc=$?; printf 'F4B_COMPOSITION_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
