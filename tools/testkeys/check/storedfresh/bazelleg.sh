#!/usr/bin/env bash
# One leg of the executed reference, run inside a --script pod so that the change-base snapshots
# can be staged before Bazel starts.
#
#   tools/testkeys/check/storedfresh/bazelleg.sh <base sha> <label>...
#
# Why not the runner's own --bazel mode, which reference.sh uses for every other chunk: the
# targets of //packages/envoy/internal/dispatch/store declare `data` in the repository
# @dispatch_migrations_base, whose repository rule ends the build with
#
#   change_base: @dispatch_migrations_base requires LEGION_BASE_SNAPSHOTS with an absolute
#   directory; run python3 bazel/stage-change-base.py <base sha> <directory>
#
# (bazel/change_base.bzl:52, seen in run 20261227T034158Z-91fc06795e92-fa9b). A repository rule
# reads the Bazel client's environment, and the runner exports LEGION_BASE_SHA there but stages no
# snapshots and gives no way to add a variable; its own `bazel query` then exits 7 and it stores no
# leg at all, so 200 labels lose their reference for 32. `.github/workflows/ci.yaml` stages them in
# its own step ("Stage the base files used by sandboxed tests": `python3
# bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$snapshots"`, then
# LEGION_BASE_SNAPSHOTS into the environment), and this does the same, with the commit's own
# script and the commit's own Bazel.
#
# It leaves the same archive the runner's --bazel mode leaves — `ordinary/bep.json` and
# `ordinary/testlogs` — under the Job's store key, so reference.sh reads it the same way.
#
# Environment: SF_LEG_OUT (default $TMPDIR/storedfresh-leg: in a build Job /work is root's and the
# command runs as uid 1000), SF_LEG_TIMEOUT (default 18000 seconds).
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
# The commit under test is given, not read from the checkout: this Job runs at the leg ref, whose
# tree is that commit's with this harness laid over it, and the build metadata must name the
# commit, or `observe` reports that the run's events name another one and every row of the chunk
# loses its reference.
base=${1:?usage: bazelleg.sh <base sha> <commit sha> <label>...}
commit=${2:?usage: bazelleg.sh <base sha> <commit sha> <label>...}
shift 2
(($#)) || { echo "usage: bazelleg.sh <base sha> <commit sha> <label>..." >&2; exit 64; }
[[ $base =~ ^[0-9a-f]{40}$ ]] || { echo "FATAL: '$base' is no full commit hash" >&2; exit 64; }
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "FATAL: '$commit' is no full commit hash" >&2; exit 64; }

W=${SF_LEG_OUT:-${TMPDIR:-/tmp}/storedfresh-leg}
TIMEOUT=${SF_LEG_TIMEOUT:-18000}
mkdir -p "$W"/{bin,logs,out/ordinary} || { echo "FATAL: cannot make $W" >&2; exit 70; }
exec > >(tee -a "$W/logs/bazelleg.log") 2>&1
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }
publish() { # NAME FILE
	[ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] || return 0
	"$RT_STORE" put "$2" "$1" >/dev/null 2>&1 || say "could not store $1"
}
stage_note() { # NAME TEXT
	say "STAGE $1: $2"
	printf '%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "$2" >"$W/logs/stage-$1.txt"
	publish "stage-$1.txt" "$W/logs/stage-$1.txt"
}

say "$commit: $# label(s), base $base, leg ref $(git -C "$root" rev-parse HEAD), out $W"
stage_note 00-start "the tools and the change base"

# ---------------------------------------------------------------- Bazel, from this commit's pins
# shellcheck source=/dev/null
. "$here/bazeltools.sh"
BZ_TREE=$root BZ_HOME=$W
export BZ_TREE BZ_HOME
install_bazel || { stage_note 90-no-bazel "the pins of this commit gave no Bazel"; exit 70; }

# ---------------------------------------------------------------- the change base
# bazel/stage-change-base.py makes this directory itself and refuses one that is already there
# ("snapshot destination already exists"), so nothing here makes it and each attempt starts from
# nothing.
snapshots=$W/change-base
staged=0
for attempt in "--fetch-missing-blobs" ""; do
	rm -rf "$snapshots"
	say "staging the change base of $base${attempt:+ with $attempt}"
	# shellcheck disable=SC2086 # the empty attempt must disappear
	if (cd "$root" && timeout -k 30 1800 python3 bazel/stage-change-base.py $attempt "$base" "$snapshots") \
		>"$W/logs/stage-change-base.out" 2>&1; then
		staged=1
		break
	fi
	say "that staging exited nonzero; its last lines:"
	tail -n 8 "$W/logs/stage-change-base.out"
done
publish stage-change-base.out "$W/logs/stage-change-base.out"
if ((staged == 0)); then
	stage_note 91-no-change-base "bazel/stage-change-base.py made no snapshots of $base"
	exit 70
fi
say "the change base of $base is staged: $(find "$snapshots" -maxdepth 1 -mindepth 1 | wc -l) entry(ies), $(du -sh "$snapshots" | cut -f1)"
# A repository rule reads the client's environment, which is why these are exported and not
# passed as --test_env.
export LEGION_BASE_SHA=$base LEGION_BASE_SNAPSHOTS=$snapshots
stage_note 01-staged "the change base is staged; the tests begin"

# ---------------------------------------------------------------- the tests
bep=$W/out/ordinary/bep.json
flags=(--config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$commit"
	"--build_event_json_file=$bep" --nobuild_event_json_file_path_conversion
	"--test_env=LEGION_BASE_SHA=$base")
say "bazel test over $# label(s)"
start=$(date -u +%s)
(cd "$root" && timeout -k 60 "$TIMEOUT" "$W/bin/bazel" test "${flags[@]}" "$@")
status=$?
say "bazel test exited $status after $(($(date -u +%s) - start))s (3 is a test failure, which is still a reference; 124 is the ${TIMEOUT}s bound)"
echo "$status" >"$W/out/ordinary/test.rc"

# ---------------------------------------------------------------- the archive, as --bazel leaves it
logs=$(cd "$root" && "$W/bin/bazel" info bazel-testlogs 2>/dev/null)
if [ -n "$logs" ] && [ -d "$logs" ]; then
	mkdir -p "$W/out/ordinary/testlogs"
	cp -a "$logs/." "$W/out/ordinary/testlogs/" || say "WARNING: not every test log was copied"
else
	say "FATAL: bazel names no testlogs directory"
	exit 70
fi
[ -s "$bep" ] || { say "FATAL: the build event file is empty"; exit 70; }
say "the leg holds $(find "$W/out/ordinary/testlogs" -name 'test.xml' | wc -l) test.xml and $(find "$W/out/ordinary/testlogs" -name 'test.log' | wc -l) test.log file(s), and a build event file of $(du -h "$bep" | cut -f1)"
archive=$W/artifacts.tar.gz
tar -czf "$archive" -C "$W/out" ordinary || { say "FATAL: cannot pack the leg"; exit 70; }
publish artifacts.tar.gz "$archive"
say "stored artifacts.tar.gz, $(stat -c%s "$archive") bytes, under this Job's store key"
stage_note 02-stored "the leg is stored"
# The leg is the archive; a failing test is evidence, not an error of this script.
exit 0
