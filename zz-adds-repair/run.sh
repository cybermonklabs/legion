#!/usr/bin/env bash
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd) || exit 1
root=$(git rev-parse --show-toplevel) || exit 1
if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
	printf '%s\n' 'DISPATCH_TEST_DATABASE_URL must name the remote runner test database.' >&2
	exit 2
fi
out=${ADDS_REPAIR_OUT:-/work/out/adds-repair}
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
	step "$name" fail "$root/packages/envoy" "$signature" go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/docs -run "$regex"
	git -C "$root" apply -R "$here/$patch" || exit 1
}

cd "$root" || exit 1
sha256sum -c "$here/oracle.sha256" || exit 1
step head pass "$root/packages/envoy" '' go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/docs -run '^TestAnEditParsesTheSameMarkdownOnce$'
if ((bad != 0)); then
	printf 'ADDS REPAIR stopped before controls because the head did not pass; logs: %s\n' "$out"
	exit 1
fi

seams=$(cat "$here/seams.txt")
scratch=$(mktemp -d) || exit 1
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/seams" || exit 1
git archive --output="$scratch/seams.tar" "$seams" || exit 1
tar -xf "$scratch/seams.tar" -C "$scratch/seams" || exit 1
git -C "$scratch/seams" apply --check "$here/first-commit.patch" || exit 1
git -C "$scratch/seams" apply "$here/first-commit.patch" || exit 1
step first-commit fail "$scratch/seams/packages/envoy" 'the edit parsed a whole document [2-9][0-9]* times to compare it, want [12]' go test -tags testhooks -count=1 -timeout 60s -v ./internal/dispatch/docs -run '^TestAnEditParsesTheSameMarkdownOnce$'
patched control-4 controls/4-nothing-is-shared.patch '^TestAnEditParsesTheSameMarkdownOnce$' 'the edit parsed a whole document [2-9][0-9]* times to compare it, want [12]'
patched control-7 controls/7-the-guard-runs-the-operations-again.patch '^TestAnEditParsesTheSameMarkdownOnce$' 'the edit parsed a whole document [2-9][0-9]* times to compare it, want [12]'
sha256sum -c "$here/oracle.sha256" || exit 1
printf 'ADDS REPAIR done, bad=%s; complete logs: %s\n' "$bad" "$out"
exit "$bad"
