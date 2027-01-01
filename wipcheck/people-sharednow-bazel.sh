#!/usr/bin/env bash
# people-sharednow-bazel.sh: Gazelle, the changelog, the notes, whether each planted fault applies, and the Bazel tests of the packages of the shared writes
exec bash wipcheck/people-inboxes-bazel.sh --gazelle //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //scripts/e2e/lib:sign_in_waves_judge_test //scripts:bun_test_e2e_guide_links //scripts:bun_test_semantic_line_breaks_guides \
  //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/envoy/checks/dead-code:deadcode_test \
  //packages/envoy/internal/cipher/logindb:logindb_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test //packages/envoy/internal/cipher/ends:ends_test \
  //packages/envoy/internal/cipher/natshold:natshold_test //packages/envoy/internal/cipher/natscallout/... //packages/envoy/cmd/cipherd:cipherd_ended_rights_test
