#!/bin/bash
# usage: rtcount.sh <commit> <log> <count> <-test.run regexp> <label...>: rt.sh with -test.count
commit=$1 log=$TMPDIR/impl-10403/$2 n=$3 run=$4; shift 4
args=(); for l in "$@"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$commit" "${args[@]}" --test-arg "-test.run=$run" --test-arg "-test.count=$n" --test-arg -test.v --out "$log" > "$log.client" 2>&1
echo "exit $?"; tr -d "\026" < "$log" | grep -cE -- '--- PASS: Test[A-Za-z]* '; tr -d "\026" < "$log" | grep -cE -- '--- FAIL: Test[A-Za-z]* '
