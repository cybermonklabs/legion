#!/usr/bin/env bash
# Run from the integrated repository checkout, on a remote build machine with its own PostgreSQL.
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

work=$(mktemp -d /work/out/servers-review.XXXXXX) || exit 70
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

outage=TestAFailedRoomQuestionKeepsItsClassificationAndReleasesTheTurn
held=TestAnEditStoresTheTextTheOtherServerHeld
asks=TestAnEditAsksTheOtherServersBeforeItsLock

run_case() {
	local name=$1 want=$2 tops=$3 leaves=$4 package=$5 pattern=$6 failure=${7:-} rc
	(cd packages/envoy && go test -json -tags testhooks -count=1 -timeout 180s -parallel 1 -run "$pattern" "$package") >"$work/$name.jsonl" 2>&1
	rc=$?
	python3 "$here/check_log.py" "$work/$name.jsonl" "$want" "$tops" "$leaves" "$rc" "$failure" || bad=1
}

control() {
	local patch=$1 name=$2 leaves=$3 pattern=$4 failure=$5
	if ! git apply "$here/controls/$patch"; then
		printf 'STEP %s: control patch did not apply\n' "$name"
		bad=1
		return
	fi
	active_patch=$here/controls/$patch
	run_case "$name" fail 1 "$leaves" ./internal/dispatch/api/ "$pattern" "$failure"
	if ! git apply -R "$active_patch"; then
		printf 'STEP %s: could not restore the production source\n' "$name" >&2
		exit 70
	fi
	active_patch=''
}

unformatted=$(cd packages/envoy && gofmt -l internal/dispatch/docs/{preloaded_edit,stored_head,livewrite,lostedit,mutation}.go \
	internal/dispatch/api/{edit_time_servers_hooks_test,edit_time_rig_hooks_test,issue_close_rooms_test}.go)
rc=$?
printf 'STEP gofmt: exit %s, unformatted=[%s]\n' "$rc" "$unformatted"
[[ $rc == 0 && -z $unformatted ]] || bad=1

(cd packages/envoy && go vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/api) >"$work/vet.log" 2>&1
rc=$?
cat "$work/vet.log"
printf 'STEP vet: want exit 0, got %s\n' "$rc"
((rc == 0)) || exit 1

control 1-unclassified-acquisition.patch control-1 2 "^$outage\$/^conditional=(true|false)\$/^statement=false\$" "$outage/conditional=false/statement=false"
control 2-stale-guard.patch control-2 4 "^$held\$/^guarded_" "$held"
control 3-second-share-wait.patch control-3 1 "^$asks\$/^with_a_precondition\$" "$asks/with_a_precondition"
control 4-classify-statement-as-outage.patch control-4 2 "^$outage\$/^conditional=(true|false)\$/^statement=true\$" "$outage/conditional=false/statement=true"
((bad == 0)) || exit 1

run_case head-api pass 5 16 ./internal/dispatch/api/ "^($outage|$held|$asks|TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument|TestACanceledRoomQuestionReleasesTheEditsTurn)\$"
run_case head-docs pass 3 -1 ./internal/dispatch/docs/ '^(TestAColdEditLoadsItsDocumentOnceAndNotUnderTheLock|TestALoadBeforeLockFailureKeepsItsRefusalAndReleasesTheTurn|TestALoadBeforeLockPanicKeepsThePanicAndReleasesTheTurn)$'

printf 'Repair checks ended: failures=%s; logs=%s\n' "$bad" "$work"
exit "$bad"
