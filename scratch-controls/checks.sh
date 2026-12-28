#!/usr/bin/env bash
# Every part runs, whatever the one before it answered. "=== END <part> exit <n>" gives each answer.
root=$(cd "$(dirname "$0")/.." && pwd); cd "$root/packages/envoy" || exit 1
part() {
  local name=$1; shift
  echo "=== BEGIN $name $(date -u +%T)"; go test -count=1 -v -timeout 60m "$@"; echo "=== END $name exit $? $(date -u +%T)"
}
wanted=" $* "
has() { [[ $wanted == "  " || $wanted == *" $1 "* ]]; }
has storetest && part storetest -run '^(TestAnotherSetterOfARoleAndARetiredTableAreFaults|TestTheRequestPoolSetsItsRoleInTheFourWays|TestTheDatabasesFunctionsSetNoRole)$' ./internal/dispatch/store/storetest/
has process && part process -tags multiprocess -run '^TestEveryJobAndSocketOfAServerSendsOnlyItsOwnStatements$' ./cmd/dispatch/
has statements && part statements -run '^(TestEachMountedRouteSucceedsWhereItsStatementsAreJudged|TestAHandlerThatSetsItsOwnRoleIsNamed|TestTheRoutesThatCanHideARowAreAskedAndAHiddenRowIsSeen|TestAllPublicDeploymentUnchanged|TestNoContentCallerUsesTheRetiredSessionTables|TestEveryWriteRouteAnswersAsWithEveryProjectPublic.*|TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic.*)$' ./internal/dispatch/api/
has walks && part walks -run '^(TestNoWriteAnswerNamesAHiddenProjectsAgent[0-9]+|TestAWritesAnswerNamesHiddenToWhoMaySeeIt[0-9]+)$' ./internal/dispatch/api/
has prune && part prune -run '^TestPruneRemovesRowsOlderThanTenMinutesAndKeepsNewerOnes$' ./internal/dispatch/processes/

has hiding && part hiding -run '^(TestTheRoutesThatCanHideARowAreAskedAndAHiddenRowIsSeen|TestEachMountedRouteSucceedsWhereItsStatementsAreJudged|TestAHandlerThatSetsItsOwnRoleIsNamed|TestNoContentCallerUsesTheRetiredSessionTables)$' ./internal/dispatch/api/
has own && part own-api -run 'Snippet|GitHubAuthority' ./internal/dispatch/api/
has own && part own-loops -run '^(TestPruneRemovesRowsOlderThanTenMinutesAndKeepsNewerOnes|TestARefusedCreationWebhookIsFoundByTheVerifyReadAndTheHeadStaysOpen|TestRunReturnsWithinItsBoundOnceItsContextEnds|TestReadiness.*)$' ./internal/dispatch/processes/ ./internal/dispatch/cireconcile/ ./internal/dispatch/embedqueue/ ./internal/dispatch/readiness/
has own && part own-callers -run '^TestEveryGitHubCallerCountsUnderItsOwnKind$' ./cmd/dispatch/
