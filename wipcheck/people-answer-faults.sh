#!/usr/bin/env bash
# people-answer-faults.sh: every planted fault of the change, then the sign-in at the hub with each answer stored first again
bash wipcheck/why.sh $(cd packages/envoy/internal/cipher/projectaccess/testdata/mutants && ls nats-people-*first*.patch nats-people-late-*.patch nats-people-full-waits-*.patch nats-people-unstored-*.patch nats-people-marked-*.patch nats-people-stop-*.patch | sed s/.patch//)
echo "ANSWER_FAULTS_EXIT $?"
patch -p1 < packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-people-full-waits-for-the-store.patch || exit 1
cd packages/envoy && go test -tags testhooks -count=1 -timeout 30s -run '^TestASignInWaitsForTheStoreOnlyWhereDispatchTakesSomethingAway$' ./internal/cipher/natscallout/
echo "ANSWER_SIGN_IN_STORED_FIRST_EXIT $? (1 is wanted)"
