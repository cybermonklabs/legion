#!/usr/bin/env bash
# Run from the repository, with files/ laid over the base commit. Each patch is taken back after its step.
# `run.sh` runs the static checks, the named tests, the lock-order test on both trees and the controls.
# `run.sh full` runs the whole refs package too.
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd) || exit 70
root=$(git rev-parse --show-toplevel) || exit 70
cd "$root" || exit 70
if [[ -n ${LEGION_TEST_PG_DSN:-} ]]; then
	export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
fi
if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
	printf '%s\n' 'A Job-owned PostgreSQL server is required through LEGION_TEST_PG_DSN or DISPATCH_TEST_DATABASE_URL.' >&2
	exit 70
fi

work=$(mktemp -d) || exit 70
printf 'Run artifacts: %s\n' "$work"
bad=0
undo=()
restore() {
	((${#undo[@]})) || return 0
	"${undo[@]}" || { printf 'The tree could not be restored: %s\n' "${undo[*]}" >&2; return 1; }
	undo=()
}
trap restore EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

refs=./internal/dispatch/refs
docs=./internal/dispatch/docs
lock_order=TestTheDecisionsStepsWritersTakeTheStoreLockOrder
refs_tests=(
	TestAVersionStoresWhatTheStatementOfEveryExcerptStores
	TestTheExcerptStatementsAnswerAsMainOverEveryState
	TestAVersionSendsOnlyTheExcerptsThatDiffer
	TestAVersionNamesTheMentionThatLostItsExcerpt
	TestAVersionOfADocumentOwedWholeSendsEveryExcerpt
	TestARowIsWrittenOnlyWhenItIsOwedOrItsExcerptChanges
	TestTheFreshnessIsOneRowPerDocument
	TestExcerptsMovedNamesTheTargetsWhoseServedAnswerTheWriteMoves
	TestQueuedExcerptsKeepAnExcerptOfTheSameVersion
	TestNoWriteTouchesAMentionRowWhoseExcerptItLeaves
	TestTheExcerptWritesRunUnderTheirOwnBound
)
docs_tests=(
	TestAVersionWriteSendsEachNewOrChangedExcerptOnce
	TestAVersionAndItsDrainsWriteOnlyTheMentionRowsWhoseExcerptChanges
	TestComputedMentionRecordingKeepsQueuedVersionsAndRebuilds
	TestComputedMentionInsertionPreservesRecordingSemantics
	TestComputedMentionInsertionPreservesSurvivorRows
	TestALargeVersionWritesNoMentionRowAndItsDrainsOnlyTheChangedOnes
	"$lock_order"
)

static() { # name command...
	local name=$1 rc
	shift
	(cd packages/envoy && "$@") >"$work/$name.log" 2>&1
	rc=$?
	cat "$work/$name.log"
	printf 'STEP %s: want exit 0, got %s\n' "$name" "$rc"
	((rc == 0)) || bad=1
}

run_case() { # name want package test...
	local name=$1 want=$2 package=$3 pattern rc
	shift 3
	pattern="^($(IFS='|' && printf '%s' "$*"))\$"
	(cd packages/envoy && go test -json -tags testhooks -count=1 -timeout 15m -run "$pattern" "$package") >"$work/$name.jsonl" 2>&1
	rc=$?
	python3 "$here/check_log.py" "$work/$name.jsonl" "$want" "$rc" "$@" || bad=1
}

control() { # patch package test...
	local patch=$here/controls/$1.patch name=${1%%-*}
	if ! git apply "$patch"; then
		printf 'STEP control-%s: the patch does not apply\n' "$1"
		bad=1
		return
	fi
	undo=(git apply -R "$patch")
	run_case "control-$name-${2##*/}" fail "${@:2}"
	restore || exit 70
}

mapfile -t gofiles < <(sed -n 's#^packages/envoy/##p' "$here/files.txt" | grep '\.go$')
static gofmt bash -c 'unformatted=$(gofmt -l "$@") || exit; printf "%s" "$unformatted"; [[ -z $unformatted ]]' _ "${gofiles[@]}"
static vet go vet "$refs" "$docs" ./internal/dispatch/api ./cmd/dispatch-seed
static vet-testhooks go vet -tags testhooks "$refs" "$docs" ./internal/dispatch/api
((bad == 0)) || exit 1

run_case refs pass "$refs" "${refs_tests[@]}"
run_case docs pass "$docs" "${docs_tests[@]}"

if git apply -R "$here/follow.patch"; then
	undo=(git apply "$here/follow.patch")
	run_case lock-order-before observe "$docs" "$lock_order"
	restore || exit 70
else
	printf 'STEP lock-order-before: follow.patch cannot be taken back here\n'
	bad=1
fi

control a-an-owed-row-is-not-written "$refs" TestARowIsWrittenOnlyWhenItIsOwedOrItsExcerptChanges TestAVersionStoresWhatTheStatementOfEveryExcerptStores
control b-the-record-raises-no-freshness "$refs" TestTheFreshnessIsOneRowPerDocument TestAVersionSendsOnlyTheExcerptsThatDiffer
control c-a-cleared-excerpt-is-empty-strings "$refs" TestAVersionStoresWhatTheStatementOfEveryExcerptStores
control d-the-step-ignores-a-queued-version "$refs" TestAVersionStoresWhatTheStatementOfEveryExcerptStores
control d-the-step-ignores-a-queued-version "$docs" TestComputedMentionRecordingKeepsQueuedVersionsAndRebuilds
control e-planning-reports-nothing-queued "$docs" TestComputedMentionRecordingKeepsQueuedVersionsAndRebuilds
control f-whole-only-while-the-owed-row-is-above-the-freshness "$refs" TestAVersionOfADocumentOwedWholeSendsEveryExcerpt
control g-the-step-always-records-whole "$refs" TestAVersionSendsOnlyTheExcerptsThatDiffer
control g-the-step-always-records-whole "$docs" TestAVersionWriteSendsEachNewOrChangedExcerptOnce

if [[ ${1:-} == full ]]; then
	(cd packages/envoy && go test -json -tags testhooks -count=1 -timeout 30m -skip '^(TestExcerptStatementPlans|TestStatementTimings)$' "$refs") >"$work/refs-suite.jsonl" 2>&1
	python3 "$here/check_log.py" "$work/refs-suite.jsonl" suite "$?" || bad=1
fi
printf 'Excerpt checks ended: failures=%s; logs=%s\n' "$bad" "$work"
exit "$bad"
