#!/usr/bin/env bash
# From the repository root, with files/ laid over the commit in base.txt and DISPATCH_TEST_DATABASE_URL set.
# `run.sh` compiles, runs the new tests from the smallest, then each control. `run.sh full` adds the older tests.
# Each patch is taken back after its step, and a failed step does not stop the next one.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(git rev-parse --show-toplevel) bad=0
cd "$root" || exit 1
pm=./internal/dispatch/pmdoc/ docs=./internal/dispatch/docs/ api=./internal/dispatch/api/
step() { # name want directory command...
	local name=$1 want=$2 dir=$3 out rc got ran skipped started=$SECONDS
	shift 3
	out=$(mktemp)
	(cd "$dir" && "$@" </dev/null) >"$out" 2>&1
	rc=$?
	got=pass
	((rc == 0)) || got=fail
	if grep -q 'build failed\|setup failed' "$out"; then got='build failed'; fi
	ran=$(grep -c '^=== RUN' "$out") skipped=$(grep -c -- '--- SKIP' "$out")
	echo "STEP $name: want $want, got $got (ran $ran, skipped $skipped, $((SECONDS - started)) s)"
	[[ $got == "$want" ]] || bad=1
	if [[ $1 == go && $2 == test ]]; then
		if ((ran == 0)); then echo "  no test ran"; bad=1; fi
		if ((skipped > 0)); then grep -- '--- SKIP' "$out"; bad=1; fi
		grep -E '^(--- |ok|FAIL|panic)' "$out" | cut -c1-300
	fi
	if [[ $got != "$want" ]]; then
		cat "$out"
	elif [[ $got == fail ]]; then
		grep -vE '^\s*(=== |--- )' "$out" | cut -c1-500 | sed -n 1,12p
	else
		grep -E 'batches: |bytes of blocks' "$out" | cut -c1-300
	fi
}
patched() { # patch name want command...
	local patch=$1
	shift
	if ! git apply "$here/$patch"; then echo "STEP $1: the patch does not apply"; bad=1; return; fi
	step "$1" "$2" packages/envoy "${@:3}"
	git apply -R "$here/$patch" || { echo "$patch cannot be taken back"; exit 1; }
}
T=(go test -tags testhooks -count=1 -v)
control() { # patch test package
	echo "CONTROL $1 against $2"
	patched "controls/$1.patch" "$1" fail "${T[@]}" -run "^$2\$" "$3"
}
formatted() { local files; files=$(gofmt -l "$@") && [[ -z $files ]] || { echo "not formatted: $files"; return 1; }; }

mapfile -t gofiles < <(cd "$here/files" && find . -name '*.go' | sed 's#^\./##' | sort)
step format pass . formatted "${gofiles[@]}"
step vet-pmdoc pass packages/envoy go vet -tags testhooks $pm ./internal/dispatch/pmdoc/pmdoctest/
step vet-docs pass packages/envoy go vet -tags testhooks $docs
step vet-docs-untagged pass packages/envoy go vet $docs
step vet-api pass packages/envoy go vet -tags testhooks $api

step pmdoc pass packages/envoy "${T[@]}" -run '^(TestATablesChangedRowsReadBackAsTheWholeTable|TestADeletedRowLeavesTheRowBesideItAsItWas|TestATableWithARowOnTwoLinesReadsBackWhole|TestCountBlockWorkReportsARenderAndItsParse|TestATablesSplicedRowsRenderAsTheWholeTable|TestRunsSpliceToTheWholeRender|TestIncrementalRenderLayoutRecordsBlocksAndSize)$' $pm
step batch pass packages/envoy "${T[@]}" -run '^TestABatchOnATableSettlesAsTheWholeTable$' $docs
step batch-reads pass packages/envoy "${T[@]}" -run '^TestABatchOfHeaderEditsReadsEachTableBackOnce$' $docs
control 10-read-each-whole-table-again TestABatchOfHeaderEditsReadsEachTableBackOnce $docs
control 1-keep-the-pair-under-the-last-table-alone 'TestABatchOnATableSettlesAsTheWholeTable$/^one_table' $docs
for case in 'two_tables_that_share_ids' 'a_cell_id_in_two_tables' 'a_cell_id_in_two_tables,_one_of_which_loses_it' 'a_cell_without_an_id' 'a_cell_id_that_the_edit_repeats'; do
	control 6-pair-tables-whatever-their-ids "TestABatchOnATableSettlesAsTheWholeTable\$/^$case" $docs
done
control 7-ignore-ids-repeated-before-the-edit 'TestABatchOnATableSettlesAsTheWholeTable$/^a_cell_id_in_two_tables,_one_of_which_loses_it' $docs
control 8-ignore-cells-without-an-id 'TestABatchOnATableSettlesAsTheWholeTable$/^a_cell_without_an_id' $docs
control 9-ignore-ids-repeated-after-the-edit 'TestABatchOnATableSettlesAsTheWholeTable$/^a_cell_id_that_the_edit_repeats' $docs
if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
	echo "DISPATCH_TEST_DATABASE_URL is not set, so no test below can run"
	exit 1
fi
for test in TestAnEditKeepsTheOffsetsOfAWholeRender TestASpliceDeclinesAfterASchemaInstall TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce; do
	step "$test" pass packages/envoy "${T[@]}" -run "^$test\$" $docs
done
step count pass packages/envoy "${T[@]}" -run '^TestOneCellCostsTheSameInALongTable$' $api

control 2-edit-the-rendered-tree-without-ids TestAnEditKeepsTheOffsetsOfAWholeRender $docs
control 3-never-splice-an-edit TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce $docs
control 4-splice-under-any-schema TestASpliceDeclinesAfterASchemaInstall $docs
control 5-never-the-short-way TestOneCellCostsTheSameInALongTable $api

base=$(cat "$here/base.txt") test=packages/envoy/internal/dispatch/api/edit_time_rows_hooks_test.go
if git cat-file -e "$base^{commit}" 2>/dev/null; then
	before=$(mktemp -d)
	git worktree add --detach "$before/base" "$base" && cp "$test" "$before/base/$test" &&
		step count-on-the-base fail "$before/base/packages/envoy" "${T[@]}" -run '^TestOneCellCostsTheSameInALongTable$' $api
	git worktree remove --force "$before/base"
else
	echo "STEP count-on-the-base: NOT RUN, this checkout does not hold $base"
	bad=1
fi

if [[ ${1:-} == full ]]; then
	step older-docs pass packages/envoy "${T[@]}" -run '^(TestApplyOperationRefusesCodeWithAPipeAfterABackslashInATableCell|TestARowInsertThatReadsBackOtherwiseIsRefused|TestReplacementBrokePassesAPanicOnAsAnError|TestUploadRenderOnceCountsTheRendersOfAnUpload|TestAnEditParsesTheSameMarkdownOnce|TestRenderReuse.*|TestForkReads.*|TestAColdWriteLoadsNoRoom|TestColdWritesSettledOneAfterAnotherLoadTheDocumentOnce|TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits|TestTheClonedForkMatchesTheReadPointsForkAcrossTheCorpus|TestAClonedForkAndItsRoomAreIndependent|TestEveryForkLeavesTheWriteAuthoringUnderItsForksClientID|TestAPanickedWriteLeavesNoForkForTheTransactionsLaterWrites|TestAMarginWrite.*|TestADeletionTheRoomTakesAfterAWritesReadIsVersionedAfterTheWrite|TestAnAnchorWhoseQuoteTheRoomDeletedIsOrphanedByTheVersionWrite|TestARoomChangeAfterAWritesReadCostsItsVersionNoRender|TestACaptureNeverReusesARenderingTheForkHasMovedPast)$' $docs
	step rig pass packages/envoy "${T[@]}" -run '^TestTheRigFindsTheSpanOfAnEdit$' $api
fi
echo "ROW DOCS done, bad=$bad"
exit $bad
