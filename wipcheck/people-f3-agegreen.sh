#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
packages=(./internal/login/people ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/closer ./internal/cipher/ends ./cmd/cipherd)
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet "${packages[@]}"; else go -C packages/envoy vet -tags "$tag" "${packages[@]}"; fi
  rc=$?
  printf 'F3_AGE_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLossResolutionUsesAdmittedAuthority|TestUnknownListUsesPresentNamedAuthority|TestLateCutCompletionLeavesCurrentAuthorityAlone|TestALostContactAndAFirstListReachTheOldPathByThePersonAlone|TestOnlyAPositivelyStoredLegacyPathIsExcludedFromAProjectCut|TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone|TestDelayedAnswerKeepsAReconnectionAfterTheFind|TestAnUncertainDelayedConnectionKeepsItsRowOpenUntilAPromptAnswer|TestALookCutsWhatARowNamesAndNothingElse|TestAnAnswerThatComesLateCutsAndFinishesNothing|TestAnInquiry.*|TestALookAsksAboutTheOpenRowsAndFinishesThoseThatHoldNoConnection|TestAnEndOfAKindThatNoConnectionCarriesStaysOpen|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut)$' ./internal/login/people ./internal/cipher/sessionpath ./internal/cipher/closer ./cmd/cipherd
rc=$?
printf 'F3_AGE_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-resolution-omits-member nats-people-resolution-trusts-unknown-list nats-people-resolution-first-session-only nats-people-resolution-ignores-old-path nats-people-resolution-cuts-kept-project nats-people-unknown-list-is-unconditional-loss nats-people-contact-ignores-legacy-limits nats-people-completion-finishes-new-event nats-people-completion-ignores-current-state nats-people-completion-rejects-confirmation nats-people-legacy-reader-trusts-every-path nats-cut-predicate-client-name nats-cut-predicate-ignores-age nats-cut-answer-age-without-delay nats-cut-uncertain-age-finishes nats-closer-younger-cut nats-closer-question-for-each-connection nats-cut-unknown-kind-counts-as-done
rc=$?
printf 'F3_AGE_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
