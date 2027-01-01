#!/usr/bin/env bash
# people-nl9-bazel.sh: Gazelle, the changelog, whether each planted fault applies, and the Bazel tests of the layout, the grants, the topology and the hubs that render them
exec bash wipcheck/people-inboxes-bazel.sh --gazelle //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //scripts:bun_test_e2e_guide_links //scripts:bun_test_semantic_line_breaks_guides //packages/envoy/checks/dead-code:deadcode_test \
  //packages/envoy/natslayout/... //packages/envoy/natsgrant/... //packages/envoy/natsproof/... //packages/envoy/natslevel/... //packages/envoy/topology/... //packages/envoy/infra/gcp/... //packages/envoy/infra/core/... \
  //packages/envoy/internal/cipher/config/... //packages/envoy/internal/cipher/natscallout/...
