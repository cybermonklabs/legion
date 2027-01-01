#!/usr/bin/env bash
# people-lostseven.sh LABEL...: named Bazel tests, two at a time, with the time of a case that is over its cap and the last lines of each red log
JOBS=${JOBS:-2} bash wipcheck/people-inboxes-bazel.sh "$@"; rc=$?
grep -hE 'cap [0-9]+ s|SHARD|too long' /tmp/bt.log | cut -c1-500 | sort -u | head -40
for l in $(find -L /work/tmp/bazel -path '*testlogs*' -name test.log 2>/dev/null); do
  n=$l; l=$(mktemp); tr -d '\026' <"$n" >"$l"; if grep -qE '^(--- FAIL|FAIL|panic)|cap [0-9]+ s' "$l"; then echo "== $n"; grep -nE -- '--- FAIL|^panic|cap [0-9]+ s|_test\.go:[0-9]+: .*(want|gave up)' "$l" | cut -c1-400 | head -20; tail -n 12 "$l" | cut -c1-300; fi
done
echo "LOSTSEVEN_EXIT $rc"; exit $rc
