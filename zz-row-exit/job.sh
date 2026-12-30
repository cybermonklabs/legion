#!/usr/bin/env bash
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd); cd "$root" || exit 1
out=/work/out/row-exit; mkdir -p "$out"; bad=0
D=packages/envoy/internal/dispatch/api/tests/documents; M=$D/edit_time_measure_hooks_test.go
echo "HEAD $(git rev-parse HEAD)"
fail() { echo "BAD: $1"; bad=1; }
unit() { (cd packages/envoy && go test -tags testhooks -count=1 -v ./internal/dispatch/api/tests/documents -run "$1" </dev/null) >"$out/$2.log" 2>&1; }
[[ -z $(gofmt -l packages/envoy/internal/dispatch) ]] || fail gofmt
(cd packages/envoy && go vet -tags testhooks ./internal/dispatch/api/tests/documents) && echo "VET passed" || fail vet

unit '^(TestARowIsOverItsLimitByItsMedian|TestTheRigFindsTheSpanOfAnEdit|TestOneCellCostsTheSameInALongTable)$' head || fail "the tests of the rig"
grep -E '^ *--- (PASS|FAIL)|^ok|^FAIL' "$out/head.log"
sed -i 's/if hold > holdGoal || request > requestGoal {/if hold > holdGoal {/' "$M"; git --no-pager diff -U0 -- "$M" | grep '^[-+]	'
unit '^TestARowIsOverItsLimitByItsMedian$' no-request && fail "a request over its limit is not counted, and the test passes"
grep -E '_test.go:[0-9]+:|^ *--- FAIL' "$out/no-request.log" | cut -c1-200
git checkout -q -- "$M"

timed() { # name hold request want
	sed -i -E "s/^(	holdGoal +=) .*/\\1 $2/; s/^(	requestGoal +=) .*/\\1 $3/" "$M"
	bash packages/envoy/scripts/edit-time.sh any prose 1 change </dev/null >"$out/timed-$1.log" 2>&1; local code=$?
	echo "TIMED $1 limits $2 $3: exit $code, $(grep -c '^MEDIAN' "$out/timed-$1.log") rows, $(grep -c '^MEDIAN.*(over' "$out/timed-$1.log") over"
	grep -E 'rows are over a limit|^--- FAIL' "$out/timed-$1.log" | cut -c1-240
	[[ $4 == 0 && $code == 0 || $4 != 0 && $code != 0 ]] || { fail "timed $1 ended with $code"; tail -n 20 "$out/timed-$1.log" | cut -c1-300; }
	git checkout -q -- "$M"
}
timed wide 100.0 100.0 0
timed narrow-hold 0.0001 100.0 1
timed narrow-request 100.0 0.0001 1

ROW='^(TestADeletedRowLeavesTheRowBesideItAsItWas|TestAReadCallsInexactEachNodeThatDiffersFromItsElement|TestAReadOfAnOddAttributeCallsInexactEachNodeThatDiffersFromItsElement|TestARowPutInAgainWithOtherIDsCountsAsChanged|TestASpliceDeclinesUnderAnotherSchema|TestATableWithARowOnTwoLinesReadsBackWhole|TestATablesChangedRowsReadBackAsTheWholeTable|TestATablesSplicedRowsRenderAsTheWholeTable|TestAWriteIntoAnInexactDocumentStoresTheSameUpdate|TestAWriteSkipsWhatTheEditLeftAlone|TestAWriteThatSkipsUnchangedBlocksStoresTheSameUpdate|TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate|TestAnEditOfOneBlockListsNothingInTheOthers|TestAnEditOfOneCellListsTheOtherRowsAndNotTheirCells|TestOnlyADocumentReadFromItsElementsSaysWhichNodesAreInexact|TestRunsSpliceToTheWholeRender|TestSpliceDeclinesWhereTheOldTableCannotBeRead)$'
arm() { # name arguments...
	local name=$1; shift
	(cd packages/envoy && go test -race -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/pmdoc "$@" </dev/null) >"$out/pmdoc-$name.log" 2>&1 || fail "pmdoc $name"
	echo "PMDOC $name $(grep -E '^(ok|FAIL)	' "$out/pmdoc-$name.log" | tr '\t' ' ')"
	grep -E '^--- PASS: Test(TableRowsPlacesEveryRowAndCell|IncrementalRenderMatchesTheWholeRenderOn(ALarge|TheFix))' "$out/pmdoc-$name.log"
}
(cd packages/envoy && go test -race -tags testhooks -c -o /dev/null ./internal/dispatch/pmdoc) || fail "pmdoc does not build"
adds() { git apply zz-row-exit/pmdoc-of-17244.patch || fail "the patch to #17244's pmdoc"; }
row() { git apply -R zz-row-exit/pmdoc-of-17244.patch || fail "the patch back"; }
for round in 1 2; do
	if ((round == 1)); then
		arm "$round-whole"; arm "$round-without-the-rows-tests" -skip "$ROW"; adds; arm "$round-17244"; row
	else
		adds; arm "$round-17244"; row; arm "$round-without-the-rows-tests" -skip "$ROW"; arm "$round-whole"
	fi
done
echo "ROW EXIT done, bad=$bad"
exit $bad
