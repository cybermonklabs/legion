#!/usr/bin/env bash
# people-answer-new.sh [GO TEST FLAG...]: the tests of the answer that is handed out before it is stored
cd packages/envoy || exit 1
rc=0
t() { local pkg=$1 run=$2; shift 2; go test -tags testhooks -count=1 "$@" -run "$run" "$pkg" || rc=1; }
t ./internal/cipher/projectaccess/ '^(TestOnlyAnAnswerThatTakesNothingAwayIsHandedOutBeforeItIsStored|TestAnswersHandedOutFirstAreWrittenTwoAtATimeAndWaitInABoundedNumber|TestAWriteThatFailsAfterTheHandOutLeavesTheMarksOfAFailedWrite|TestALateWriteDoesNotReplaceANewerAnswer|TestAwaitKeptWaitsForTheAnswersHandedOutFirst)$' "$@"
t ./internal/cipher/natscallout/ '^(TestASignInWaitsForTheStoreOnlyWhereDispatchTakesSomethingAway|TestAHangingDispatchAdmitsAKeptNotHeldSessionWithinTheDecisionsBudget)$' "$@"
t ./cmd/cipherd/ '^TestStop' "$@"
echo "ANSWER_NEW_EXIT $rc"
exit $rc
