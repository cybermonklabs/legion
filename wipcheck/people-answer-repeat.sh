#!/usr/bin/env bash
# people-answer-repeat.sh COUNT [GO TEST FLAG...]: the new tests and each test that this change adapted, many times
cd packages/envoy || exit 1
n=$1; shift
rc=0
t() { local pkg=$1 run=$2; go test -tags testhooks -count="$n" -timeout 20m "${flags[@]}" -run "$run" "$pkg" || rc=1; }
flags=("$@")
t ./internal/cipher/projectaccess/ '^(TestOnlyAnAnswer|TestAnswersHandedOutFirst|TestAWriteThatFails|TestALateWrite|TestAwaitKept|TestAMemberKindRead|TestAFullKept|TestTheKept|TestADemotion|TestAnOlderAnswer|TestOneAnswerIsKept|TestEveryOutage)'
t ./internal/cipher/hold/ '^(TestHeldWhen|TestAHanging|TestHoldGate|TestTheHoldGates)'
t ./internal/cipher/natscallout/ '^(TestASignInWaits|TestAHangingDispatch)'
t ./internal/cipher/api/ '^(TestIntrospectionReadsThePrimaryIncludingHolds|TestABatchReadsTokensInOnePrimaryStatement)$'
t ./internal/cipher/enroll/ '^TestWhileDispatchCannotBeAsked'
t ./internal/cipher/requests/ '^(TestWhileDispatchCannotBeAsked|TestAnApproverReadsTheKeptKind|TestAKept|TestTheKept|TestWhileDispatch)'
t ./internal/cipher/proxy/ '^TestHeldAirlockCarriedCallWhileDispatchIsDown$'
t ./cmd/cipherd/ '^(TestStop|TestADispatchThatDoesNotAnswerIsNoFailedReadOfADatabase$)'
echo "ANSWER_REPEAT_EXIT $rc"
exit $rc
