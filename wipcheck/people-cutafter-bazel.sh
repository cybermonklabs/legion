#!/usr/bin/env bash
# people-cutafter-bazel.sh: Gazelle, the guides, the changelog, the apply check of the planted faults, and every Bazel part that the follow-up to the cut reaches, with the times of the cut's live parts
set -uo pipefail; E=//packages/envoy
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test //docs/site:broker_refusals_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/closer:all $E/internal/cipher/ends:all $E/internal/cipher/api:all $E/internal/holdrecord:all $E/internal/cipher/natscallout:all $E/cmd/cipher-refgen/... $E/cmd/cipherd:all; rc=$?
grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' /tmp/bt.log | tr -s ' ' | cut -c1-160
echo "CUTAFTER_BAZEL_EXIT $rc"; exit $rc
