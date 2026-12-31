#!/usr/bin/env bash
# people-answer-bazel.sh: whether Gazelle would write another build file, and the Bazel tests nearest to the change
exec bash wipcheck/people-air-bazel.sh //:gazelle_test //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/cmd/architecture-check:architecture_notes \
  //packages/envoy/internal/cipher/projectaccess:projectaccess_test //packages/envoy/internal/cipher/hold:hold_test //packages/envoy/internal/cipher/natscallout:natscallout_test //packages/envoy/internal/cipher/natscallout:natscallout_postgres_test \
  //packages/envoy/internal/cipher/enroll:enroll_test //packages/envoy/internal/cipher/requests:requests_test //packages/envoy/internal/cipher/proxy:proxy_test
