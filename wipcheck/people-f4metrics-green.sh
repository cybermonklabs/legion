#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
importers=(./internal/login/people ./internal/cipher/natscallout ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./cmd/cipherd)
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" "${importers[@]}"
  rc=$?; printf 'F4METRICS_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -timeout 300s -json ./internal/login/people >"$TMPDIR/people-f4metrics.json"
rc=$?
grep -E '"Output":"(--- |ok|FAIL| +[a-z_]+_test.go)' "$TMPDIR/people-f4metrics.json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/'
printf 'F4METRICS_PEOPLE_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4metrics.json" --package github.com/sjawhar/envoy/internal/login/people
rc=$?; printf 'F4METRICS_PEOPLE_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
selected='^(TestTheFollowersQuestionSaysWhyDispatchDidNotAnswer|TestTheBinaryFollowsDispatchWithTheCutOffAndOnlyWithKeys|TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick|TestACutHasBegunOnceALookHasFoundItsRows|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$'
go -C packages/envoy test -tags testhooks -count=1 -timeout 180s -json -run "$selected" ./cmd/cipherd >"$TMPDIR/people-f4metrics-command.json"
rc=$?
grep -E '"Output":"(--- |ok|FAIL| +[a-z_]+_test.go)' "$TMPDIR/people-f4metrics-command.json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/'
printf 'F4METRICS_COMMAND_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4metrics-command.json" --package github.com/sjawhar/envoy/cmd/cipherd "-run=$selected"
rc=$?; printf 'F4METRICS_COMMAND_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -timeout 600s ./internal/cipher/natscallout ./internal/cipher/sessionlist ./internal/cipher/sessionpath
rc=$?; printf 'F4METRICS_IMPORTERS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
n=nats-people
bash wipcheck/why.sh $n-metrics-no-startup-zeros $n-metrics-stale-answer-renews $n-metrics-one-cause $n-metrics-failure-not-counted \
  $n-metrics-own-answers-only $n-metrics-forgets-contact $n-metrics-unstarted-contact $n-metrics-cuts-as-database \
  $n-composition-one-cause $n-composition-metrics-unserved
rc=$?; printf 'F4METRICS_FAULTS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh $n-composition-without-keys $n-composition-stops-with-cut-off $n-composition-losses-unwired $n-composition-starts-without-look $n-composition-waits-for-tick \
  $n-contact-epoch-repeats $n-cut-off-stops-polling $n-old-request-renews-contact $n-pre-restore-answer $n-receipt-time-contact $n-resume-confirms-newer-contact $n-unstarted-contact-delays-loss \
  $n-follower-confirms-before-cuts $n-follower-contact-from-answer $n-follower-expiry-every-round $n-follower-network-under-lock $n-follower-overlapping-questions $n-follower-stops-after-overtaken
rc=$?; printf 'F4METRICS_MOVED_FAULTS_EXIT %d\n' "$rc"
exit "$rc"
