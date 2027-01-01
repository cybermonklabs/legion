#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
packages=(./internal/login/people ./internal/login/people/rights ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/closer ./internal/cipher/ends ./internal/cipher/natscallout ./cmd/cipherd)
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet "${packages[@]}"; else go -C packages/envoy vet -tags "$tag" "${packages[@]}"; fi
  rc=$?
  printf 'F3_KIND_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLossResolutionUsesAdmittedAuthority|TestUnknownListUsesPresentNamedAuthority|TestUnknownListUsesCurrentMemberAndProjectRights|TestEachConnectionCarriesItsOwnMemberKind|TestLateCutCompletionLeavesCurrentAuthorityAlone|TestALostContactAndAFirstListReachTheOldPathByThePersonAlone|TestOnlyAPositivelyStoredLegacyPathIsExcludedFromAProjectCut|TestAPersonLabelIsRecognisedWithoutItsIdentity|TestALookResolvesALossOfDispatchsListBesideTheEndedRecords|TestALateAnswerIsNotJudgedByRightsFromBefore|TestALossWaitsWhileTheListCannotBeReadAndTheEndedRecordsAreCut)$' ./internal/login/people ./internal/cipher/sessionpath ./internal/cipher/natscallout ./cmd/cipherd
rc=$?
printf 'F3_KIND_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-resolution-omits-member nats-people-resolution-trusts-unknown-list nats-people-resolution-first-session-only nats-people-resolution-ignores-old-path nats-people-resolution-cuts-kept-project nats-people-unknown-list-is-unconditional-loss nats-people-contact-ignores-legacy-limits nats-people-completion-finishes-new-event nats-people-completion-ignores-current-state nats-people-completion-rejects-confirmation nats-people-legacy-reader-trusts-every-path nats-people-connection-kind-ignored nats-people-unknown-public-cut nats-people-label-kind-is-service nats-people-late-answer-keeps-old-rights
rc=$?
printf 'F3_KIND_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
