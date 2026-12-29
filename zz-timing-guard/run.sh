#!/usr/bin/env bash
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd) || exit 1
root=$(git rev-parse --show-toplevel) || exit 1
if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
	printf '%s\n' 'DISPATCH_TEST_DATABASE_URL must name the remote runner test database.' >&2
	exit 2
fi
out=${TIMING_GUARD_OUT:-/work/out/timing-guard}
mkdir -p "$out" || exit 1
bad=0

step() {
	local name=$1 want=$2 directory=$3 signature=$4 rc=0 got=pass
	shift 4
	printf 'COMMAND %s: ' "$name"
	printf '%q ' "$@"
	printf '\n'
	(cd "$directory" && "$@" </dev/null) >"$out/$name.log" 2>&1 || rc=$?
	cat "$out/$name.log"
	((rc == 0)) || got=fail
	if [[ $want == pass ]]; then
		if ((rc != 0)); then bad=1; fi
	else
		if ((rc == 0)) || ! grep -Eq "$signature" "$out/$name.log"; then bad=1; fi
	fi
	if grep -Eq 'build failed|setup failed|no tests to run|--- SKIP:|panic:|fatal error:' "$out/$name.log"; then
		bad=1
	fi
	printf 'STEP %s: want %s, got %s, exit=%s\n' "$name" "$want" "$got" "$rc"
}

patched() {
	local name=$1 patch=$2 regex=$3 signature=$4
	if ! git -C "$root" apply --check "$here/$patch" || ! git -C "$root" apply "$here/$patch"; then
		printf 'STEP %s: patch does not apply\n' "$name"
		bad=1
		return
	fi
	step "$name" fail "$root/packages/envoy" "$signature" go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/api -run "$regex"
	git -C "$root" apply -R "$here/$patch" || exit 1
}
cd "$root" || exit 1
step format pass "$root" '' bash -c 'test -z "$(gofmt -l packages/envoy/internal/dispatch/api/edit_time_measure_hooks_test.go packages/envoy/internal/dispatch/api/edit_time_rig_hooks_test.go)"'
step guard pass "$root/packages/envoy" '' go test -tags testhooks -count=1 -timeout 120s -v ./internal/dispatch/api -run '^TestTheRigFindsTheSpanOfAnEdit$/a_guard_on_the_place_that_an_edit_changes$'
if ((bad != 0)); then exit 1; fi
patched old-ancestor old-ancestor-guard.patch '^TestTheRigFindsTheSpanOfAnEdit$/a_guard_on_the_place_that_an_edit_changes$' 'the edit was answered (400 INVALID_PRECONDITION|409 PRECONDITION_FAILED)'
printf 'TIMING GUARD done, bad=%s; complete logs: %s\n' "$bad" "$out"
exit "$bad"
