#!/usr/bin/env bash
# people-cutfix-bazel.sh: Gazelle, the guides, the apply check of the planted faults, and every Bazel part of the packages that the cut's last repairs reach, with their times
set -uo pipefail; E=//packages/envoy
JOBS=2 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/ends:all $E/internal/cipher/natscallout:all $E/internal/cipher/closer:all $E/internal/cipher/api:all $E/natslevel/... $E/internal/holdrecord/... $E/cmd/cipher-refgen/... $E/cmd/cipherd:all; rc=$?
for p in connection_cut frozen_server list_look; do for f in bazel-testlogs/packages/envoy/cmd/cipherd/cipherd_${p}_test/test.xml; do echo "PART_TIME $p $(grep -oE '<testsuite [^>]*' $f | grep -oE ' time="[0-9.]+"' | head -1)"; done; done
echo "CUTFIX_BAZEL_EXIT $rc"; exit $rc
