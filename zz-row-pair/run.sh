#!/usr/bin/env bash
# From the repository root, with files/ laid over the base commit. Each patch is taken back after its step.
# `run.sh` gives the diagnosis and the controls of the read-back; `run.sh full` gives each other check of pmdoc too.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(git rev-parse --show-toplevel) bad=0
cd "$root" || exit 1
pm=./internal/dispatch/pmdoc/
step() { # name want command...
	local name=$1 want=$2 out rc got ran
	shift 2
	out=$(mktemp)
	(cd packages/envoy && "$@" </dev/null) >"$out" 2>&1
	rc=$?
	got=pass
	((rc == 0)) || got=fail
	if grep -q 'build failed\|setup failed' "$out"; then got='build failed'; fi
	ran=$(grep -c '^=== RUN' "$out")
	echo "STEP $name: want $want, got $got (ran $ran, skipped $(grep -c -- '--- SKIP' "$out"))"
	[[ $got == "$want" ]] || bad=1
	if [[ $1 == go && $2 == test ]] && ((ran == 0)); then echo "  no test ran"; bad=1; fi
	grep -E '^(--- |ok|FAIL|panic)|pairs of tables|% ?\)|declined by guard' "$out" | cut -c1-600 | head -40
	if [[ $got != pass ]]; then grep -vE '^\s*(=== |--- )' "$out" | cut -c1-500 | head -24; fi
	if [[ $got != "$want" ]]; then tail -60 "$out" | cut -c1-800; fi
	if [[ $name == use || $name == diagnose* ]]; then cat "$out"; fi
}
patched() { # patch name want command...
	local patch=$1
	shift
	if ! git apply "$here/$patch"; then echo "STEP $1: the patch does not apply"; bad=1; return; fi
	step "$@"
	git apply -R "$here/$patch" || { echo "$patch cannot be taken back"; exit 1; }
}
T=(go test -tags testhooks -count=1 -v)
pair='^(TestATablesChangedRowsReadBackAsTheWholeTable|TestADeletedRowLeavesTheRowBesideItAsItWas|TestATableWithARowOnTwoLinesReadsBackWhole)$'
new='^(TestATablesChangedRowsReadBackAsTheWholeTable|TestADeletedRowLeavesTheRowBesideItAsItWas|TestATableWithARowOnTwoLinesReadsBackWhole|TestATablesSplicedRowsRenderAsTheWholeTable|TestRunsSpliceToTheWholeRender|TestASpliceDeclinesUnderAnotherSchema|TestCountBlockWorkReportsARenderAndItsParse)$'
old='^(TestIncrementalRender.*|TestSplice.*|TestAnEditBesideARunWrittenBySegmentsKeepsEveryOtherBlocksBytes|TestValidDocumentRenderWithLayoutIsTheValidatingRender|TestCountReadBacksReportsEachParse|TestAnEditsTableCellsTakeTheAlignmentTheirMarkdownReadsBackWith)$'
diagnose=packages/envoy/internal/dispatch/pmdoc/zz_diagnose_test.go
cp "$here/zz_diagnose_test.go.txt" "$diagnose"
patched as-before.patch diagnose-before-the-fix fail "${T[@]}" -run '^TestDiagnosePairs$' $pm
step diagnose pass "${T[@]}" -run '^TestDiagnosePairs$' $pm
rm -- "$diagnose"
patched as-before.patch pair-before-the-fix fail "${T[@]}" -run "$pair" $pm
step new pass "${T[@]}" -run "$new" $pm
control() { # patch test
	patched "$1" "$(basename "$1" .patch)" fail "${T[@]}" -run "^$2\$" $pm
}
control controls/11-settle-the-row-beside-the-gap.patch TestATablesChangedRowsReadBackAsTheWholeTable
control controls/11-settle-the-row-beside-the-gap.patch TestADeletedRowLeavesTheRowBesideItAsItWas
control controls/12-short-way-beside-a-row-on-two-lines.patch TestATablesChangedRowsReadBackAsTheWholeTable
control controls/12-short-way-beside-a-row-on-two-lines.patch TestATableWithARowOnTwoLinesReadsBackWhole
if [[ ${1:-} == full ]]; then
	patched 0-stubs.patch red-on-stubs fail "${T[@]}" -run "$new" $pm
	step old pass "${T[@]}" -run "$old" $pm
	step untagged pass go test -count=1 -v -run '^(TestATablesChangedRowsReadBackAsTheWholeTable|TestRunsSpliceToTheWholeRender|TestIncrementalRenderLayoutRecordsBlocksAndSize)$' $pm
	step vet-pmdoc pass go vet -tags testhooks $pm ./internal/dispatch/pmdoc/pmdoctest/
	mkdir -p packages/envoy/internal/dispatch/pmdoc/zzuse && cp "$here/use.go.txt" packages/envoy/internal/dispatch/pmdoc/zzuse/main.go
	step use pass go run ./internal/dispatch/pmdoc/zzuse
	rm -r -- packages/envoy/internal/dispatch/pmdoc/zzuse
	control controls/1-short-way-with-a-span.patch TestATablesChangedRowsReadBackAsTheWholeTable
	control controls/2-never-the-short-way.patch TestATablesChangedRowsReadBackAsTheWholeTable
	control controls/3-rows-matched-without-their-ids.patch TestATablesChangedRowsReadBackAsTheWholeTable
	control controls/4-copy-the-line-above.patch TestATablesSplicedRowsRenderAsTheWholeTable
	control controls/5-copy-from-a-table-with-broken-rows.patch TestATablesSplicedRowsRenderAsTheWholeTable
	control controls/6-count-the-copied-lines.patch TestCountBlockWorkReportsARenderAndItsParse
	control controls/7-first-match-and-not-the-most.patch TestRunsSpliceToTheWholeRender
	control controls/8-runs-without-the-ids.patch TestRunsSpliceToTheWholeRender
	control controls/9-splice-under-any-schema.patch TestASpliceDeclinesUnderAnotherSchema
	control controls/10-a-splice-loses-the-mark.patch TestASpliceDeclinesUnderAnotherSchema
fi
echo "ROW PAIR done, bad=$bad"
exit $bad
