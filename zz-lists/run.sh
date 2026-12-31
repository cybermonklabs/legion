#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root/packages/envoy" || exit 1
out=/work/out/lists; mkdir -p "$out"; bad=0; D=internal/dispatch; T=$D/api/tests/documents
fail() { echo "BAD: $1"; bad=1; }
echo "HEAD $(git rev-parse HEAD)"
new() { go test -tags testhooks -count=1 -timeout 1200s -v ./$D/refs -run '^TestTheWorkOfALongWriteGrowsWithItsListsNotTheirProduct$' </dev/null >"$out/$1.log" 2>&1; local code=$?
	echo "NEW-TEST $1: exit=$code"; grep -aE '^ *--- |^ok|rows: |handle [0-9]+ rows|_test.go:[0-9]+:|^panic:|\[build failed\]|\.go:[0-9]+:[0-9]+:' "$out/$1.log" | cut -c1-240 | sed -n '1,90p'; return $code; }
sweep() { go test -tags testhooks -count=1 -timeout 3000s -v ./$T -run '^TestZZEachListStatementUnderTheGeneralPlan$' </dev/null >"$out/sweep-$1.log" 2>&1 || fail "sweep $1"
	echo "SWEEP-OF $1"; grep -aE '^(SWEEP|STEP|NAMED|SWEEP-UNREAD)|--- |_test.go:[0-9]+:|^panic:|\[build failed\]|\.go:[0-9]+:[0-9]+:' "$out/sweep-$1.log" | cut -c1-900; }
new repaired || { fail 'the new test'; tail -n 60 "$out/repaired.log" | cut -c1-260; }
sweep repaired
cp -r "$root/zz-lists/main/." "$root/" || fail 'copy the files of main'
new main && fail 'the control passes'
grep -aq 'it compares each stored row with each entry of its list' "$out/main.log" || fail 'the control fails for another reason'
sweep main
echo "LISTS done, bad=$bad"; exit $bad
