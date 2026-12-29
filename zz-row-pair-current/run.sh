#!/usr/bin/env bash
# run.sh [all]: from the repository root, needs Go and no database.
# The checks speak for one tree of pmdoc only, so another one ends the run.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(git rev-parse --show-toplevel) bad=0
cd "$root" || exit 1
outdir=/work/out/row-pair-current
mkdir -p "$outdir" || exit 1
dir=packages/envoy/internal/dispatch/pmdoc added=packages/envoy/internal/dispatch/pmdoc/zz_pair_test.go
want=$(cat "$here/pmdoc-tree.txt") got=$(git rev-parse "HEAD:$dir")
if [[ $got != "$want" || -n $(git status --porcelain -- "$dir") ]]; then
	echo "INPUT want the tree $want of $dir with nothing changed, got $got and:"
	git status --short -- "$dir"
	exit 2
fi
echo "INPUT commit $(git rev-parse HEAD), $dir $got, $(go version)"
trap 'rm -f -- "$added"' EXIT
cp "$here/zz_pair_test.go.txt" "$added" || exit 1

check() { # name pass|fail|observe reason test patch...
	local name=$1 want=$2 because=$3 test=$4 out rc got ran skipped patch at started=$SECONDS
	shift 4
	for patch; do
		git apply "$here/$patch" || { echo "STEP $name: $patch does not apply"; exit 1; }
	done
	out="$outdir/$name-$test.log"
	(cd packages/envoy && go test -tags testhooks -count=1 -v -run "^$test\$" ./internal/dispatch/pmdoc/ </dev/null) >"$out" 2>&1
	rc=$?
	cat "$out"
	for ((at = $#; at > 0; at--)); do
		git apply -R "$here/${!at}" || { echo "STEP $name: ${!at} cannot be taken back"; exit 1; }
	done
	git diff --quiet -- "$dir" || { echo "STEP $name: the tree is not as it was"; exit 1; }
	ran=$(grep -c '^=== RUN' "$out") skipped=$(grep -c -- '--- SKIP' "$out")
	got="exit $rc"
	if grep -q 'build failed\|setup failed' "$out"; then
		got='build failed'
	elif grep -q '^panic: ' "$out"; then
		got=panic
	elif ((rc == 0 && ran > 0 && skipped == 0)); then
		got=pass
	elif ((rc != 0)) && grep -q -- "^--- FAIL: $test " "$out"; then
		got=fail
		if [[ $want == fail ]] && ! grep -qE -- "$because" "$out"; then got='fail for another reason'; fi
	fi
	echo "STEP $name against $test: want $want, got $got (ran $ran, skipped $skipped, $((SECONDS - started)) s)"
	grep -E '^(PAIR|DIFFERS|DIAGNOSIS|old table|new table|whole read|pair read|  its Block|  row )|^    [a-z_]+\.go:[0-9]+: [0-9]+ pairs of tables' "$out" | cut -c1-1500
	if [[ $want == observe ]]; then
		if [[ $got == fail ]]; then grep -E '^    [a-z_]+\.go:' "$out" | cut -c1-300 | sed -n 1,3p; fi
		return
	fi
	if [[ $got != "$want" ]]; then
		bad=1
		grep -vE '^\s*(=== |--- PASS)' "$out" | cut -c1-800 | sed -n 1,60p
	elif [[ $got == fail ]]; then
		grep -E -- "$because" "$out" | cut -c1-300 | sed -n 1,2p
	fi
}
control() { # patch test reason
	check "$1" fail "$3" "$2" "controls/$1.patch"
}
read_back=TestATablesChangedRowsReadBackAsTheWholeTable
splice=TestATablesSplicedRowsRenderAsTheWholeTable
runs=TestRunsSpliceToTheWholeRender
work=TestCountBlockWorkReportsARenderAndItsParse
schema=TestASpliceDeclinesUnderAnotherSchema
again=TestARowPutInAgainWithOtherIDsCountsAsChanged

if [[ ${1:-} == runs ]]; then
	check baseline pass - "$runs"
	if ((bad == 0)); then
		control 7-first-match-and-not-the-most "$runs" 'write [0-9]+ blocks for [0-9]+ edits'
		control 8-runs-without-the-ids "$runs" 'which the edit changed'
	fi
	echo "ROW RUNS FIXTURE done, bad=$bad"
	exit "$bad"
fi

export DIAGNOSE_WANT='the 34 seeds'
check diagnose-before pass - TestDiagnosePairs before-the-fix.patch tables-of-the-first-run.patch
DIAGNOSE_WANT=none
check diagnose-after pass - TestDiagnosePairs tables-of-the-first-run.patch
check diagnose-after-every-line-end pass - TestDiagnosePairs

check baseline pass - $schema
check baseline pass - $again
if [[ ${1:-} == all ]]; then
	for test in $read_back $splice $runs $work TestADeletedRowLeavesTheRowBesideItAsItWas TestATableWithARowOnTwoLinesReadsBackWhole; do
		check baseline pass - "$test"
	done
fi

control 1-short-way-with-a-span $splice 'the splice with the table as it was gives'
check 1-by-the-read-back observe - $read_back controls/1-short-way-with-a-span.patch
control 3-rows-matched-without-their-ids $again 'settles otherwise by the pair'
control 4-copy-the-line-above $splice 'the splice with the table as it was gives'
control 5-copy-from-a-table-with-broken-rows $splice 'the splice with the table as it was gives'
control 6-count-the-copied-lines $work 'the splice with the table as it was reported'
control 7-first-match-and-not-the-most $runs 'write [0-9]+ blocks for [0-9]+ edits'
control 8-runs-without-the-ids $runs 'which the edit changed'
control 10-a-splice-loses-the-mark $schema "a splice's layout under an equal schema: a splice .* answered false, want true"
control 11-settle-the-row-beside-the-gap $read_back 'settles otherwise by the pair'
control 11-settle-the-row-beside-the-gap TestADeletedRowLeavesTheRowBesideItAsItWas 'by the pair the deletion of a row changes a cell'
control 12-short-way-beside-a-row-on-two-lines $read_back 'settles otherwise by the pair'
control 12-short-way-beside-a-row-on-two-lines TestATableWithARowOnTwoLinesReadsBackWhole 'reads the changed row alone beside a row on two lines'
if [[ ${1:-} == all ]]; then
	control 2-never-the-short-way $read_back 'pairs were read back by their changed rows, want at least a third'
	control 9-splice-under-any-schema $schema 'another schema: a splice .* answered true, want false'
fi
echo "ROW PAIR CURRENT done, bad=$bad"
exit $bad
