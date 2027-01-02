#!/usr/bin/env bash
# people-answer-bazel-two.sh: the apply check over all planted faults, Gazelle, and the tests of cmd/cipherd that need the tag multiprocess
exec bash wipcheck/people-air-bazel.sh //:gazelle_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_login_test
