#!/bin/bash
# usage: rt.sh <commit> <log name> <-test.run regexp, or - for none> <label...>: runs the labels on the remote route and prints each result
commit=$1 log=$TMPDIR/impl-10403/$2 run=$3; shift 3
args=(); for l in "$@"; do args+=(--bazel "$l"); done
[ "$run" = - ] || args+=(--test-arg "-test.run=$run")
"$LEGION_REMOTE_TEST" --ref "$commit" "${args[@]}" --test-arg -test.v --out "$log" > "$log.client" 2>&1
echo "exit $?"
tr -d "\026" < "$log" | grep -E '^(//|ERROR|FAILED|Executed)|PASSED in|FAILED in|^\s*--- (FAIL|PASS)|_test\.go:[0-9]+:|panic:|\.go:[0-9]+:[0-9]+: ' | grep -v '=== ' | awk '!s[$0]++' | cut -c1-600 | head -${LINES_MAX:-90}
tail -4 "$log.client" | cut -c1-300
