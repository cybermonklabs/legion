#!/usr/bin/env bash
# packages/envoy/scripts/dispatch-build-prepare.test.sh
#
# Proves that dispatch-build-prepare.sh resolves each earlier build the same in a shallow clone as
# in a whole one, with no real build. The fixture origin holds a history whose oldest commit
# carries the tag legion-envoy-v30.11.0, build-dispatch-build.sh's floor release, and later
# release tags. Each case clones it the way an agent's or a test pod's checkout is cloned: two
# commits deep, with each release tag fetched one commit deep, so every commit the cases resolve is
# present and its ancestry is beneath the cut. The real dispatch-build-prepare.sh and
# build-dispatch-build.sh are copied into the clone at packages/envoy/scripts/, so they take that
# clone as their own checkout, with a pins file of the fixture's commits. It checks:
#   - resolve previous, first-rollout and same in a shallow clone print the commit a whole clone
#     resolves, where git would read the cut as "older than the release legion-envoy-v30.11.0"
#     or "not an ancestor of HEAD", and leave the clone whole;
#   - the same with an unpushed commit on HEAD, which origin lacks;
#   - a whole clone resolves with origin unreachable, so it fetches nothing;
#   - a shallow clone whose origin is unreachable fails naming the shallow checkout and the fetch,
#     not a release older than the floor;
#   - a second resolve that starts while another holds the history lock waits for it, then finds
#     the clone whole and fetches nothing itself (origin is unreachable throughout).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly here
# mktemp on a line of its own, so that set -e ends the script if it fails.
work="$(mktemp -d)"
work="$(cd "$work" && pwd -P)"
readonly work
trap 'rm -rf "$work"' EXIT

# The fixture's git and the scripts' read no repository and no configuration of the machine's.
unset "${!GIT_@}" TWO_BUILDS_PREVIOUS DISPATCH_BUILD_CACHE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.com
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.com

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  if [[ -n "${2:-}" && -f "$work/$2.err" ]]; then
    sed 's/^/  stderr: /' "$work/$2.err" >&2
  fi
  exit 1
}

# --- The fixture origin: the floor release, two later releases, and main past them. ---
readonly origin="$work/origin"
git init -q -b main "$origin"
# GitHub serves a blob-less fetch; a file:// origin does so only with this setting.
git -C "$origin" config uploadpack.allowFilter true
commit() {
  printf '%s\n' "$1" >>"$origin/history.txt"
  git -C "$origin" add history.txt
  git -C "$origin" commit -q -m "$1"
  git -C "$origin" rev-parse HEAD
}
floor=$(commit floor)
git -C "$origin" tag legion-envoy-v30.11.0
first_rollout=$(commit first-rollout)
git -C "$origin" tag legion-envoy-v30.12.0
commit between >/dev/null
newest=$(commit newest)
git -C "$origin" tag legion-envoy-v30.13.0
tip=$(commit tip)
readonly floor first_rollout newest tip

# place_scripts <clone>: the scripts under test and the fixture's pins, at the clone's
# packages/envoy/scripts/, untracked, as a checkout holds them.
place_scripts() {
  local scripts="$1/packages/envoy/scripts"
  mkdir -p "$scripts"
  cp "$here/dispatch-build-prepare.sh" "$here/build-dispatch-build.sh" "$scripts/"
  cat >"$scripts/dispatch-build-pins.txt" <<EOF
FIRST_ROLLOUT_COMMIT=$first_rollout
FIRST_ROLLOUT_TAG=legion-envoy-v30.12.0
BASE_COMMIT=$floor
RETRY_ROLLBACK_COMMIT=$floor
RANK_FIRST_COMMIT=$floor
EOF
}

# shallow_clone <name>: a clone of main two commits deep, with each release tag one commit deep.
shallow_clone() {
  local clone="$work/$1"
  git clone -q --depth 2 --no-tags "file://$origin" "$clone"
  git -C "$clone" fetch -q --depth 1 --no-tags origin '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
  place_scripts "$clone"
  [[ "$(git -C "$clone" rev-parse --is-shallow-repository)" == true ]] ||
    fail "the fixture clone $1 is not shallow, so its cases prove nothing"
  # The control the cases rest on: git itself reads the cut as no ancestry, here.
  ! git -C "$clone" merge-base --is-ancestor "$floor" "$newest" ||
    fail "git reads the floor release as an ancestor of the newest release in the shallow clone $1, so its cases prove nothing"
}

# resolve <name> <clone> <build>: run the clone's dispatch-build-prepare.sh resolve <build>; sets
# status, and leaves standard output and error in $work/<name>.out and .err.
resolve() {
  status=0
  "$work/$2/packages/envoy/scripts/dispatch-build-prepare.sh" resolve "$3" \
    >"$work/$1.out" 2>"$work/$1.err" || status=$?
}

# resolved <name> <sha>: the run exited 0 and printed exactly <sha>.
resolved() {
  [[ "$status" -eq 0 && "$(<"$work/$1.out")" == "$2" ]]
}

no_false_reason() {
  ! grep -qE 'is older than the release|is not an ancestor of HEAD' "$work/$1.err"
}

# --- A whole clone: the reference, resolved with origin unreachable. ---
git clone -q --no-tags "file://$origin" "$work/whole"
git -C "$work/whole" fetch -q --no-tags origin '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
place_scripts "$work/whole"
git -C "$work/whole" remote set-url origin "file://$work/no-origin"
resolve whole-previous whole previous
resolved whole-previous "$newest" || fail "a whole clone did not resolve previous to $newest" whole-previous
resolve whole-first-rollout whole first-rollout
resolved whole-first-rollout "$first_rollout" ||
  fail "a whole clone did not resolve first-rollout to $first_rollout" whole-first-rollout
printf 'PASS: a whole clone resolves previous and first-rollout with origin unreachable, so it fetches nothing\n'

# --- A shallow clone: each build resolves as in the whole clone, and the clone is whole after. ---
for build in previous first-rollout same; do
  case "$build" in
  previous) want=$newest ;;
  first-rollout) want=$first_rollout ;;
  same) want=$tip ;;
  esac
  shallow_clone "shallow-$build"
  resolve "shallow-$build" "shallow-$build" "$build"
  no_false_reason "shallow-$build" ||
    fail "resolve $build in a shallow clone gave the cut's false reason" "shallow-$build"
  resolved "shallow-$build" "$want" ||
    fail "resolve $build in a shallow clone exited $status, not 0 with $want" "shallow-$build"
  [[ "$(git -C "$work/shallow-$build" rev-parse --is-shallow-repository)" == false ]] ||
    fail "resolve $build left the clone shallow" "shallow-$build"
done
printf 'PASS: resolve previous, first-rollout and same in a shallow clone print what a whole clone resolves, and leave it whole\n'

# --- An unpushed commit on HEAD, which origin lacks: the fetch leaves HEAD out. ---
shallow_clone unpushed
git -C "$work/unpushed" commit -q --allow-empty -m unpushed
unpushed=$(git -C "$work/unpushed" rev-parse HEAD)
resolve unpushed-same unpushed same
resolved unpushed-same "$unpushed" ||
  fail "resolve same with an unpushed commit on HEAD exited $status, not 0 with $unpushed" unpushed-same
resolve unpushed-previous unpushed previous
resolved unpushed-previous "$newest" ||
  fail "resolve previous with an unpushed commit on HEAD exited $status, not 0 with $newest" unpushed-previous
printf 'PASS: with an unpushed commit on HEAD, a shallow clone resolves same and previous\n'

# --- A shallow clone whose origin is unreachable: the true reason, never the cut's false one. ---
shallow_clone offline
git -C "$work/offline" remote set-url origin "file://$work/no-origin"
resolve offline offline previous
[[ "$status" -ne 0 && ! -s "$work/offline.out" ]] ||
  fail "resolve previous in a shallow clone with no origin exited $status or printed a sha" offline
no_false_reason offline || fail "resolve previous in a shallow clone with no origin gave the cut's false reason" offline
{ grep -qF "is shallow" "$work/offline.err" && grep -qF -- "--unshallow" "$work/offline.err"; } ||
  fail "resolve previous in a shallow clone with no origin does not name the shallow checkout and the fetch" offline
printf 'PASS: a shallow clone whose origin is unreachable fails naming the shallow checkout and the fetch\n'

# --- A resolve that starts while another holds the history lock waits for it. ---
# This test holds the lock as a first resolve would, with origin already unreachable, and starts a
# resolve. The resolve says it found the clone shallow before it takes the lock; from then on, a
# resolve that fetched without the lock would fetch from the unreachable origin and fail. The test
# then makes the clone whole itself, from the origin's path, as the first resolve's fetch would,
# and lets go: the waiting resolve passes only by reading the clone again under the lock and
# fetching nothing. No reading of the lock table, which a mount or a pid namespace can hide. The
# resolve gets descriptor 8 closed: a copy of the held descriptor would keep this test's lock.
shallow_clone locked
lock="$(git -C "$work/locked" rev-parse --path-format=absolute --git-common-dir)/dispatch-build-history.lock"
git -C "$work/locked" remote set-url origin "file://$work/no-origin"
exec 8>"$lock"
flock 8
"$work/locked/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/locked-waiter.out" 2>"$work/locked-waiter.err" 8>&- &
waiter=$!
# Bounded at 60 s, which only a failing run reaches.
noted=
for _ in $(seq 1200); do
  if grep -qF "is shallow; making it whole" "$work/locked-waiter.err"; then
    noted=1
    break
  fi
  kill -0 "$waiter" 2>/dev/null || break
  sleep 0.05
done
if [[ -z "$noted" ]]; then
  exec 8>&-
  wait "$waiter" || true
  fail "a resolve in a shallow clone did not say that it makes the clone whole" locked-waiter
fi
git -C "$work/locked" fetch -q --no-tags --unshallow "file://$origin" \
  '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*' 8>&-
exec 8>&-
status=0
wait "$waiter" || status=$?
[[ "$status" -eq 0 && "$(<"$work/locked-waiter.out")" == "$newest" ]] ||
  fail "a resolve that started while another held the history lock exited $status, not 0 with $newest" locked-waiter
printf 'PASS: a resolve that starts while another holds the history lock waits, then finds the clone whole and fetches nothing\n'
