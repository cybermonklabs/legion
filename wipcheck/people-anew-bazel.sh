#!/usr/bin/env bash
# people-anew-bazel.sh: whether Gazelle would write another build file, the changelog, the notes of the architecture, each fault that has to apply, and the Bazel tests of the packages
exec bash wipcheck/people-inboxes-bazel.sh --gazelle //:changelog_fragments_test //packages/envoy/cmd/architecture-check:architecture_notes //packages/envoy/scripts:airlock_mutants_apply_test //scripts/e2e/lib:sign_in_waves_judge_test \
  //packages/envoy/internal/cipher/logindb:logindb_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test //packages/envoy/internal/cipher/natscallout/...
