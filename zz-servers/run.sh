#!/usr/bin/env bash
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
active_patch=''
cleanup() {
	if [[ -n $active_patch ]]; then
		git apply -R "$active_patch" || return 1
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
bad=0
api='^(TestAnEditAsksTheOtherServersBeforeItsLock|TestAnEditStoresTheTextTheOtherServerHeld|TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue|TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument|TestACanceledRoomQuestionReleasesTheEditsTurn)$'
older='^(TestAMemberThatNeverAnswersCostsTheWaitAndAWarn|TestAFlushIsNeverSentUnderTheDocumentsAdvisoryLock|TestALiveWriteForksOnlyOnceTheOtherProcessHasStoredItsRoom|TestTheConditionalEditQueueIsCappedAcrossProcesses|TestANonMembersConditionalEditsCountForNothingAndAreDeleted|TestConditionalEditAdmissionsOfADocumentWaitOnItsQueueLockThroughOneConnection)$'

compile() {
	local rc
	(cd packages/envoy && go test -tags testhooks -c -o "$work/api.test" ./internal/dispatch/api/) >"$work/compile-api.log" 2>&1
	rc=$?
	cat "$work/compile-api.log"
	printf 'STEP compile-api: want exit 0, got %s\n' "$rc"
	return "$rc"
}

run_case() {
	local name=$1 want=$2 tops=$3 leaves=$4 package=$5 pattern=$6 failure=${7:-} rc
	(cd packages/envoy && go test -json -tags testhooks -count=1 -timeout 60s -parallel 1 -run "$pattern" "$package") >"$work/$name.jsonl" 2>&1
	rc=$?
	python3 "$here/check_log.py" "$work/$name.jsonl" "$want" "$tops" "$leaves" "$rc" "$failure" || bad=1
}

control() {
	local patch=$1 name=$2 tops=$3 leaves=$4 pattern=$5 failure=$6
	if ! git apply "$here/controls/$patch"; then
		printf 'STEP %s: control patch did not apply\n' "$name"
		bad=1
		return
	fi
	active_patch=$here/controls/$patch
	run_case "$name" fail "$tops" "$leaves" ./internal/dispatch/api/ "$pattern" "$failure"
	if ! git apply -R "$active_patch"; then
		printf 'STEP %s: could not restore the production source\n' "$name" >&2
		exit 70
	fi
	active_patch=''
}

compile || exit 1
(cd packages/envoy && go vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/api) >"$work/vet.log" 2>&1
rc=$?
cat "$work/vet.log"
printf 'STEP vet: want exit 0, got %s\n' "$rc"
((rc == 0)) || bad=1
run_case head-api pass 5 8 ./internal/dispatch/api/ "$api"
run_case head-docs pass 6 -1 ./internal/dispatch/docs/ "$older"
control 1-question-under-the-lock.patch control-1 1 2 '^TestAnEditAsksTheOtherServersBeforeItsLock$' TestAnEditAsksTheOtherServersBeforeItsLock
control 2-mark-for-every-document.patch control-2 1 1 '^TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument$' TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument
control 3-mark-without-asking.patch control-3 1 2 '^TestAnEditStoresTheTextTheOtherServerHeld$' TestAnEditStoresTheTextTheOtherServerHeld
control 4-no-late-write-share.patch control-4 1 1 '^TestAnEditStoresTheTextTheOtherServerHeld$/^taken_after_the_answer_and_before_the_lock$' TestAnEditStoresTheTextTheOtherServerHeld
control 5-leak-the-turn-on-a-question-error.patch control-5 1 2 '^TestACanceledRoomQuestionReleasesTheEditsTurn$' TestACanceledRoomQuestionReleasesTheEditsTurn
control 6-count-an-unconditional-edit.patch control-6 1 1 '^TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue$' TestAnEditWithoutAPreconditionIsNotRefusedByAFullQueue
printf 'Server checks ended: failures=%s; logs=%s\n' "$bad" "$work"
exit "$bad"
