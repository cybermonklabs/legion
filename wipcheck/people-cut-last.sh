#!/usr/bin/env bash
# people-cut-last.sh: the cut's head after its last join with main: Gazelle, the planted faults' apply check, the changed parts by Bazel, and the Go side again
set -uo pipefail; bad=0; E=//packages/envoy
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/ends:all $E/internal/cipher/natscallout:all $E/internal/cipher/closer:all $E/natsgrant:all $E/natslayout/... $E/internal/testnats:all $E/infra/core:all $E/cmd/cipherd:all $E:edited_migrations $E:squawk_migrations; rc=$?; echo "CUT_LAST_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-cut-go.sh; rc=$?; [ $rc = 0 ] || bad=1; echo "CUT_LAST_EXIT $bad"; exit $bad
