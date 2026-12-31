#!/usr/bin/env bash
# people-final813-bazel.sh: Gazelle, the guides, the apply check of the planted faults, and every Bazel part of the changed packages and of the broker
set -uo pipefail; E=//packages/envoy
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test $E/scripts:airlock_mutants_apply_test $E/internal/oidc:all $E/internal/cipher/config:all $E/internal/cipher/natscallout:all $E/internal/cipher/projectaccess:all $E/cmd/cipher-refgen/... $E/cmd/cipherd:all; rc=$?
echo "FINAL813_BAZEL_EXIT $rc"; exit $rc
