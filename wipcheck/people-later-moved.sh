#!/usr/bin/env bash
# people-later-moved.sh: the faults that part A moved are caught; then Gazelle, the changelog and every fault applies
bash wipcheck/why.sh nats-session-list-in-the-auth-services-database nats-session-list-no-hub-own-database nats-session-path-end-of-the-path-by-the-process-clock; a=$?; echo "LATER_MOVED_EXIT $a"
rm -f packages/envoy/scripts/airlock-mutants-why.sh
bash wipcheck/people-air-bazel.sh //:gazelle_test //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/internal/cipher/sessionlist:sessionlist_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test; b=$?
echo "LATER_A_EXIT faults $a bazel $b"; exit $((a+b))
