#!/usr/bin/env bash
set -u
root=$(pwd)
re='^(TestAPassWithoutAReadingOfAWaitingParentLeavesItsDebtToTheOwedPass|TestAPassWithAStaleReadingOfAWaitingParentLeavesItsDebtAndACurrentReadingPaysIt|TestAPassWithoutAReadingOfAParentWithNoOpenChildPaysItsDebt|TestAPassWithoutAReadingOfAParentThatAlreadyWaitsPaysItsDebt|TestAPassInsideTheAdmissionTransactionLeavesAStartedParentsChildWaitToTheOwedPass|TestAPassThatSettlesAStartedParentsChildWaitItselfPaysItsDebt|TestAParentLeftUnjudgedMakesTheOwedPassDueWithNoDebt|TestAParentWhoseReadFailsStaysUnjudgedAndIsReadAgainAfterItsRest|TestATaskFormParentIsJudgedOnceForItsRevisionAndAgainForANewOne|TestOneParentsFailedReadHoldsUpNoOtherUnjudgedParent|TestTheRestOfAParentWhoseReadKeepsFailingDoublesToFiveMinutesWithOneGiveUpLine|TestARestartRebuildsTheUnjudgedParentsFromTheLine|TestABootThatOwesNothingStillHasTheOwedPassJudgeAParentsChildWait|TestAParentWhoseReadFailedIsJudgedOnceDispatchAnswersAgain)$'
for p in "$root"/scratch-mutants/*.patch; do
  name=$(basename "$p" .patch)
  if ! git apply "$p"; then echo "=== MUTANT $name: PATCH DID NOT APPLY"; continue; fi
  echo "=== MUTANT $name"
  (cd packages/daemon && go test -count=1 -timeout 900s -run "$re" ./internal/admit ./internal/daemon 2>&1) | grep -E '^(--- FAIL|FAIL|ok |PASS|panic:)|^\s+--- FAIL' | head -60
  git apply -R "$p"
done
echo "=== MUTANTS DONE"
