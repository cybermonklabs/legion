#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet ./internal/login/people ./internal/cipher/sessionlist ./internal/cipher/closer ./internal/cipher/ends ./cmd/cipherd; else go -C packages/envoy vet -tags "$tag" ./internal/login/people ./internal/cipher/sessionlist ./internal/cipher/closer ./internal/cipher/ends ./cmd/cipherd; fi
  rc=$?
  printf 'F3_STEP2_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestLossResolutionUsesAdmittedAuthority|TestLateCutCompletionLeavesCurrentAuthorityAlone|TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone)$' ./internal/login/people ./internal/cipher/closer
rc=$?
printf 'F3_STEP2_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-resolution-omits-member nats-people-resolution-trusts-unknown-list nats-people-resolution-first-session-only nats-people-resolution-ignores-old-path nats-people-resolution-cuts-kept-project nats-cut-predicate-client-name nats-people-completion-finishes-new-event nats-people-completion-ignores-current-state
rc=$?
printf 'F3_STEP2_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
