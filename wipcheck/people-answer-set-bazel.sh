#!/usr/bin/env bash
# people-answer-set-bazel.sh: Gazelle, the apply check, and the Bazel targets of the packages that the setting's change touches
exec bash wipcheck/people-air-bazel.sh //:gazelle_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/cmd/architecture-check:architecture_notes \
  //packages/envoy/internal/cipher/projectaccess:projectaccess_test //packages/envoy/internal/cipher/hold:hold_test //packages/envoy/internal/cipher/api:api_test //packages/envoy/internal/cipher/proxy:proxy_test \
  //packages/envoy/cmd/cipherd:cipherd_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_login_test
