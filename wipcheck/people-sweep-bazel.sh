#!/usr/bin/env bash
# people-sweep-bazel.sh: Gazelle, the changelog check, the apply check, and the Bazel targets of the changed packages
exec bash wipcheck/people-air-bazel.sh //:gazelle_test //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test \
  //packages/envoy/internal/cipher/oauthstore:oauthstore_test //packages/envoy/internal/cipher/oauth:oauth_test \
  $(for p in logindb sessionlist sessionpath store natscallout projectaccess; do echo //packages/envoy/internal/cipher/$p:${p}_test; done) \
  //packages/envoy/cmd/cipherd:cipherd_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_test //packages/envoy/cmd/cipherd:cipherd_multiprocess_login_test
