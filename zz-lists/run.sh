#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root/packages/envoy" || exit 1
out=/work/out/lists; mkdir -p "$out"; bad=0; D=internal/dispatch; T=$D/api/tests/documents
fail() { echo "BAD: $1"; bad=1; }
echo "HEAD $(git rev-parse HEAD)"
[[ -z $(gofmt -l $D/refs internal/explaintest) ]] || fail gofmt
for tags in '' '-tags testhooks'; do
	[[ $tags ]] && hooked=./$T || hooked=
	go vet $tags ./$D/refs/... ./internal/explaintest/... ./$D/docs ./$D/api ./$D/api/core $hooked >"$out/vet.log" 2>&1 && echo "VET passed ${tags:-without a tag}" || { fail "vet $tags"; tail -n 60 "$out/vet.log" | cut -c1-300; }
done
new() { go test -tags testhooks -count=1 -timeout 1200s -v ./$D/refs -run '^TestTheWorkOfALongWriteGrowsWithItsListsNotTheirProduct$' </dev/null >"$out/$1.log" 2>&1; local code=$?
	echo "NEW-TEST $1: exit=$code"; grep -aE '^ *--- |rows: |handle [0-9]+ rows|_test.go:[0-9]+:|^panic:|\[build failed\]|\.go:[0-9]+:[0-9]+:' "$out/$1.log" | cut -c1-260 | sed -n '1,90p'; return $code; }
new repaired || { fail 'the new test'; tail -n 80 "$out/repaired.log" | cut -c1-260; }
go test -tags testhooks -count=1 -timeout 3000s ./$D/refs -run 'Excerpt|Block|Item|Refs|Reference|Replace|Link|Window|Decision|Index|Stale|Partial|Rebuild|Owed|Statement' </dev/null >"$out/refs.log" 2>&1 && tail -n 2 "$out/refs.log" || { fail 'refs'; grep -aE -A8 '^ *--- FAIL|^panic:|\[build failed\]' "$out/refs.log" | cut -c1-500 | sed -n '1,120p'; }
go test -tags testhooks -count=1 -timeout 3000s -v ./$T -run '^TestZZEachListStatementUnderTheGeneralPlan$' </dev/null >"$out/sweep.log" 2>&1 || fail sweep
grep -aE '^(SWEEP|STEP|NAMED|SWEEP-UNREAD)|--- |_test.go:[0-9]+:|^panic:|\[build failed\]|\.go:[0-9]+:[0-9]+:' "$out/sweep.log" | cut -c1-900
cp -r "$root/zz-lists/main/." "$root/" && new main && fail 'the control passes'
grep -aq 'it compares each stored row with each entry of its list' "$out/main.log" || fail 'the control fails for another reason'
git -C "$root" checkout -q -- .
echo "LISTS done, bad=$bad"; exit $bad
