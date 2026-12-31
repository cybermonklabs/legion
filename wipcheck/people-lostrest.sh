#!/usr/bin/env bash
# people-lostrest.sh LABEL...: named Bazel tests, one at a time, with the whole end of each red log
JOBS=1 bash wipcheck/people-inboxes-bazel.sh "$@"; rc=$?
echo "LOSTREST_BEGIN"; grep -nE -- '--- FAIL|^panic|cap [0-9]|too long|SLOW|exceed|_test\.go:[0-9]+:' /tmp/bt.log | cut -c1-600 | head -60; echo "LOSTREST_TAIL"; grep -v '^=== \|^ *--- PASS' /tmp/bt.log | tail -n 90 | cut -c1-400
echo "LOSTREST_EXIT $rc"; exit $rc
