#!/usr/bin/env bash
# people-sweep-faults.sh: every planted fault of the clean-ups
bash wipcheck/why.sh $(cd packages/envoy/internal/cipher/oauth/testdata/mutants && ls nats-sweep-*.patch | sed s/.patch//)
rc=$?; echo "SWEEP_FAULTS_EXIT $rc"; exit $rc
