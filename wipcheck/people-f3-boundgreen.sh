#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone|TestDelayedAnswerKeepsAReconnectionAfterTheFind|TestAnUncertainDelayedConnectionKeepsItsRowOpenUntilAPromptAnswer|TestAKnownConnectionsPresentRightDecidesAfterADelayedAnswer|TestAConnectionJustBeforeTheFindCannotStayUncertainAtEveryLook)$' ./internal/cipher/closer
rc=$?
printf 'F3_BOUND_GREEN_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-cut-known-list-stays-uncertain nats-cut-known-list-ignores-delay nats-cut-answer-age-without-delay nats-cut-uncertain-age-finishes
rc=$?
printf 'F3_BOUND_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
