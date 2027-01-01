#!/usr/bin/env bash
# people-sweep-faults.sh: every planted fault of the clean-ups and of a sign-in's reads, and each older fault whose lines this change moves
bash wipcheck/why.sh $( (cd packages/envoy/internal/cipher/oauth/testdata/mutants && ls nats-sweep-*.patch; cd ../../../sessionlist/testdata/mutants && ls nats-session-list-sweep-*.patch; cd ../../../sessionpath/testdata/mutants && ls nats-session-path-{full-reads-allowed,clean-up-keeps-its-plan,replaced-session-read-with-all,sweep-waits-for-a-login,clean-up-takes-native,number-changes-counted}.patch nats-session-path-successor-*.patch) | sed s/.patch//)
rc=$?; echo "SWEEP_FAULTS_EXIT $rc"; exit $rc
