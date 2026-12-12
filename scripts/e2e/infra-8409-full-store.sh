#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
: "${EVIDENCE_DIR:?}"
mkdir -p "$EVIDENCE_DIR"
tests=(
  TestTheHeapOfADecodedClaimIsMeasured
  TestMeasuredClaimPagesMustHaveTheSameVisibility
  TestMeasuredClaimPageDescriptionKeepsEveryState
  TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement
  TestClaimsStatementsAtTenTimesProduction
  TestLegacySandboxCensusIgnoresRetiredClaims
  TestTheBootsDatabaseReadsAreOneStatementEach
  TestEveryStoreStatementThatReadsClaimsUsesItsIndex
  TestEveryStatementThatReadsClaimsIsInTheInventory
  TestNoClaimStatementReadsTheWholeProject
)
pattern=$(IFS='|'; echo "${tests[*]}")
LEGION_WAKE_IO_DIAG=1 LEGION_CLAIMS_MEASURE=1 LEGION_CLAIMS_MEASURE_COMMIT=56b6a65002a2163bb0b48f60b66c6d9b88383b67 go -C "$root/packages/daemon" test -p 1 -parallel 1 -count=1 -v -timeout 30m \
  -run "^($pattern)$" ./internal/store ./internal/textcheck | tee "$EVIDENCE_DIR/named.log"
source "$root/scripts/e2e/lib/go-tests-passed.sh"
if go_tests_passed "$EVIDENCE_DIR/named.log" TestNameThatWasNotRun; then
  echo "UNKNOWN: named-test control accepted an absent test" >&2
  exit 1
fi
go_tests_passed "$EVIDENCE_DIR/named.log" "${tests[@]}"
echo 'VERDICT pass'
