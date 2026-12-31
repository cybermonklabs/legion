#!/usr/bin/env bash
# people-linesjoin.sh BASE: the log lines and pool metrics on the cut: both vets, the new tests, the packages that they reach, the base checks, Gazelle and the Bazel parts of those packages
set -uo pipefail; bad=0; E=//packages/envoy
bash wipcheck/people-lines.sh vet new whole || bad=1
bash wipcheck/people-migrations2.sh "$1" || bad=1
JOBS=3 bash wipcheck/people-inboxes-bazel.sh --gazelle //:gazelle_test //scripts:bun_test_semantic_line_breaks_guides //:changelog_fragments_test //docs/site:broker_refusals_test $E/scripts:airlock_mutants_apply_test $E/internal/cipher/sessionpath:all $E/internal/cipher/podperson:all $E/internal/cipher/oauth:all $E/internal/cipher/natscallout:all || bad=1
echo "LINESJOIN_EXIT $bad"; exit $bad
