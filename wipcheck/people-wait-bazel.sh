#!/usr/bin/env bash
# people-wait-bazel.sh: whether Gazelle would write another build file, and the Bazel tests nearest to the longer wait
exec bash wipcheck/people-air-bazel.sh //:gazelle_test //:changelog_fragments_test //packages/envoy/cmd/architecture-check:architecture_notes \
  //packages/envoy/internal/cipher/logindb:logindb_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test //packages/envoy/internal/cipher/natscallout/...
