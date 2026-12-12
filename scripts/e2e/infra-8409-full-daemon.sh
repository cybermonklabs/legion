#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?}"
out=$EVIDENCE_DIR
for group in daemon api supervise; do
  EVIDENCE_DIR="$out/$group" bash "$root/scripts/e2e/lib/infra-8885-full.sh" "$group"
  jq -rj 'select(.Output != null) | .Output' "$out/$group/audit.jsonl" > "$out/$group/named.log"
done
source "$root/scripts/e2e/lib/go-tests-passed.sh"
if go_tests_passed "$out/daemon/named.log" TestNameThatWasNotRun; then
  echo 'UNKNOWN: named-test control accepted an absent test' >&2
  exit 1
fi
go_tests_passed "$out/daemon/named.log" \
  TestABootBuildsMachinesForLiveClaimsOnly TestARetiredClaimIsRetriedAfterARestart \
  TestAStartOfARetiredRoleAfterARestartRetriesItsClaim TestAReopenedIssueStartsItsRolesAfterTheirMachinesWereEvicted \
  TestRetiredClaimsLeaveTheSupervisor TestHeldClaimReadsAnEvictedRetiredClaim TestTheHeapOfAMachineIsMeasured \
  TestRetiredHeldTopicMatchesBeforeAndAfterEviction TestEvictedHeldTopicDoesNotPublishWhenClaimReadFails \
  TestOperatorRequestsMatchBeforeAndAfterEviction TestControllerAgentActionsMatchBeforeAndAfterEviction \
  TestOperatorClaimListsMatchBeforeAndAfterEviction TestPauseStopMatchesBeforeAndAfterEviction \
  TestEvictedArchitectNoticesMatchRetained TestEvictedUpdateAskMatchesRetained TestEvictedMergeForwardMatchesRetained \
  TestEvictedConflictNoticeMatchesRetained TestACreateOfASupervisedClaimDoesNotReadOrWriteTheStore \
  TestACreateThatWaitsOnTheStoreHoldsNoOtherClaim TestACreateWritingItsPromptHoldsNoOtherClaim \
  TestRetiredWorkerGrantIsRevokedWhetherMachineIsEvicted TestRetiredRegistrationMatchesBeforeAndAfterEviction \
  TestRetiredControllerRegistrationMatchesBeforeAndAfterEviction TestRetiredTurnOutcomeMatchesBeforeAndAfterEviction \
  TestConcurrentCreateAndLookupShareOnePinnedRetiredMachine TestMachineOfReturnsRetiredWithoutRememberingIt \
  TestSupervisorEvictsEachCleanRetirement TestAPauseStopReadsAnEvictedRetiredClaim
go_tests_passed "$out/api/named.log" \
  TestAnOperatorsDaemonRefusesTheRegistrationOfALaunchedController TestRegisterOnARetiredClaimIsRefusedWithTheMachinesReason \
  TestRegisterRefusesAnotherSessionOnAClaimThatRecordedOne TestRegisterRefusesABootTokenNoLaunchMinted \
  TestRegisterRefusesTheBootTokenOfALaunchTheClaimHasReplaced \
  TestATurnOutcomeFromAReplacedLaunchIsRefusedAndRecordsNothing TestATurnOutcomeTheRouteCannotActOnIsRefusedAndRecordsNothing
go_tests_passed "$out/supervise/named.log" \
  TestAnEvictedMachineDecidesNothing TestRetiredEvictionRetriesAfterAReadReleasesTheLock \
  TestRetiredRegistrationRefusalUsesTheRequestFence
echo 'VERDICT pass'
