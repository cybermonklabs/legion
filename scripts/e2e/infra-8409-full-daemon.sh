#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?}"
mkdir -p "$EVIDENCE_DIR"
tests=(
  TestABootBuildsMachinesForLiveClaimsOnly
  TestARetiredClaimIsRetriedAfterARestart
  TestAStartOfARetiredRoleAfterARestartRetriesItsClaim
  TestAReopenedIssueStartsItsRolesAfterTheirMachinesWereEvicted
  TestRetiredClaimsLeaveTheSupervisor
  TestHeldClaimReadsAnEvictedRetiredClaim
  TestTheHeapOfAMachineIsMeasured
  TestOperatorRequestsMatchBeforeAndAfterEviction
  TestOperatorClaimListsMatchBeforeAndAfterEviction
  TestRetiredWorkerGrantIsRevokedWhetherMachineIsEvicted
  TestRetiredRegistrationMatchesBeforeAndAfterEviction
  TestRetiredControllerRegistrationMatchesBeforeAndAfterEviction
  TestAnOperatorsDaemonRefusesTheRegistrationOfALaunchedController
  TestRetiredRegistrationRefusalUsesTheRequestFence
  TestRegisterOnARetiredClaimIsRefusedWithTheMachinesReason
  TestRegisterRefusesAnotherSessionOnAClaimThatRecordedOne
  TestRegisterRefusesABootTokenNoLaunchMinted
  TestRegisterRefusesTheBootTokenOfALaunchTheClaimHasReplaced
  TestControllerAgentActionsMatchBeforeAndAfterEviction
  TestPauseStopMatchesBeforeAndAfterEviction
  TestEvictedArchitectNoticesMatchRetained
  TestEvictedUpdateAskMatchesRetained
  TestEvictedMergeForwardMatchesRetained
  TestEvictedConflictNoticeMatchesRetained
  TestACreateOfASupervisedClaimDoesNotReadOrWriteTheStore
  TestACreateThatWaitsOnTheStoreHoldsNoOtherClaim
  TestACreateWritingItsPromptHoldsNoOtherClaim
  TestConcurrentCreateAndLookupShareOnePinnedRetiredMachine
  TestMachineOfReturnsRetiredWithoutRememberingIt
  TestSupervisorEvictsEachCleanRetirement
  TestAPauseStopReadsAnEvictedRetiredClaim
  TestAnEvictedMachineDecidesNothing
  TestRetiredEvictionRetriesAfterAReadReleasesTheLock
)
pattern=$(IFS='|'; echo "${tests[*]}")
CGO_ENABLED=1 go -C "$root/packages/daemon" test -race -p 1 -parallel 1 -count=1 -v -timeout 25m \
  -run "^($pattern)$" ./internal/daemon ./internal/supervise ./internal/api | tee "$EVIDENCE_DIR/named.log"
source "$root/scripts/e2e/lib/go-tests-passed.sh"
if go_tests_passed "$EVIDENCE_DIR/named.log" TestNameThatWasNotRun; then
  echo "UNKNOWN: named-test control accepted an absent test" >&2
  exit 1
fi
go_tests_passed "$EVIDENCE_DIR/named.log" "${tests[@]}"
echo 'VERDICT pass'
