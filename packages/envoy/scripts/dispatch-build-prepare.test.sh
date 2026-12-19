#!/usr/bin/env bash
# packages/envoy/scripts/dispatch-build-prepare.test.sh
#
# Proves that dispatch-build-prepare.sh resolves each earlier build the same in a checkout that
# lacks refs of main's history as in a whole one, with no real build. The fixture origin holds a
# history with a commit before the one tagged legion-envoy-v30.11.0, build-dispatch-build.sh's floor
# release, and two later release tags. The cases clone it in these shapes, each cloned the way its
# checkout is made:
#   - an agent's shallow clone: two commits deep, each release tag fetched one commit deep, so every
#     commit the cases resolve is present and its ancestry is beneath the cut;
#   - a test pod's clone (legion-remote-test.sh's ordinary mode): HEAD's commit alone, fetched by
#     sha, with no tags and no origin/main;
#   - the remote runner's pull-request mode checkout: HEAD's whole history fetched by sha without
#     files, with no tags and no origin/main;
#   - a shallow clone whose cut is below the floor, holding every ref.
# The real dispatch-build-prepare.sh and build-dispatch-build.sh are copied into the clone at
# packages/envoy/scripts/, so they take that clone as their own checkout, with a pins file of the
# fixture's commits. It checks:
#   - a whole clone, and a shallow clone whose cut is below the floor, resolve with origin
#     unreachable, so they fetch nothing; a whole clone without origin/main resolves same and
#     first-rollout, which do not read it, with origin unreachable, and refuses previous by name;
#   - resolve previous, first-rollout and same in an agent's shallow clone, a pod's clone and a
#     pull-request mode checkout print the commit a whole clone resolves, where git would give
#     "older than the release legion-envoy-v30.11.0", "not an ancestor of HEAD", "no origin/main"
#     or "not a commit", and leave the checkout with origin/main, the release tags and a history
#     that is not shallow;
#   - the same with an unpushed commit on HEAD, which origin lacks;
#   - a shallow clone whose origin is unreachable fails with dispatch-build-prepare's own refusal,
#     naming the refs it lacks and the fetch it tried three times;
#   - a checkout whose origin serves main but no release tags fails with dispatch-build-prepare's
#     own refusal, naming the tag still missing after the fetch;
#   - a second resolve that starts while another holds the history lock waits for it, then finds
#     the refs and fetches nothing itself (origin is unreachable throughout).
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

readonly tags_refspec='+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'

fail() {
  printf 'FAIL: %s\n' "$1" >&2
  if [[ -n "${2:-}" && -f "$work/$2.err" ]]; then
    sed 's/^/  stderr: /' "$work/$2.err" >&2
  fi
  exit 1
}

# --- The fixture origin: a commit, the floor release, two later releases, and main past them. ---
readonly origin="$work/origin"
git init -q -b main "$origin"
# GitHub serves a blob-less fetch and a fetch of a commit by its sha; a file:// origin does so only
# with these settings.
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowReachableSHA1InWant true
commit() {
  printf '%s\n' "$1" >>"$origin/history.txt"
  git -C "$origin" add history.txt
  git -C "$origin" commit -q -m "$1"
  git -C "$origin" rev-parse HEAD
}
commit before >/dev/null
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

# agent_clone <name>: an agent's shallow clone, main two commits deep, each release tag one deep.
agent_clone() {
  local clone="$work/$1"
  git clone -q --depth 2 --no-tags "file://$origin" "$clone"
  git -C "$clone" fetch -q --depth 1 --no-tags origin "$tags_refspec"
  place_scripts "$clone"
  [[ "$(git -C "$clone" rev-parse --is-shallow-repository)" == true ]] ||
    fail "the fixture clone $1 is not shallow, so its cases prove nothing"
  # The control the cases rest on: git itself reads the cut as no ancestry, here.
  ! git -C "$clone" merge-base --is-ancestor "$floor" "$newest" ||
    fail "git reads the floor release as an ancestor of the newest release in the shallow clone $1, so its cases prove nothing"
}

# by_sha_checkout <name> <depth argument>...: a checkout made as legion-remote-test.sh makes its
# pod's, by a fetch of HEAD's sha alone, detached at it: no tags and no origin/main. With --depth 1
# it is the ordinary mode's; with --filter=blob:none and no depth, the pull-request mode's.
by_sha_checkout() {
  local clone="$work/$1"
  shift
  git init -q "$clone"
  git -C "$clone" remote add origin "file://$origin"
  git -C "$clone" fetch -q "$@" origin "$tip"
  git -C "$clone" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
  place_scripts "$clone"
  ! git -C "$clone" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null &&
    [[ -z "$(git -C "$clone" tag --list)" ]] ||
    fail "the fixture checkout $1 holds origin/main or a tag, so its cases prove nothing"
}

# holds_refs <clone>: the checkout holds origin/main, the floor and first-rollout tags, and a
# history that is not shallow.
holds_refs() {
  git -C "$work/$1" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null &&
    git -C "$work/$1" rev-parse --verify --quiet 'refs/tags/legion-envoy-v30.11.0^{commit}' >/dev/null &&
    git -C "$work/$1" rev-parse --verify --quiet 'refs/tags/legion-envoy-v30.12.0^{commit}' >/dev/null &&
    [[ "$(git -C "$work/$1" rev-parse --is-shallow-repository)" == false ]]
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

# want <build>: the commit a whole clone resolves the build to.
want() {
  case "$1" in
  previous) printf '%s\n' "$newest" ;;
  first-rollout) printf '%s\n' "$first_rollout" ;;
  same) printf '%s\n' "$tip" ;;
  esac
}

# refused <name> <text>: the run exited nonzero, printed no sha, and its refusal is
# dispatch-build-prepare's own line holding <text>.
refused() {
  [[ "$status" -ne 0 && ! -s "$work/$1.out" ]] &&
    grep -F -- "$2" "$work/$1.err" | grep -q '^dispatch-build-prepare: '
}

# --- A whole clone without origin/main: only previous reads it, so only previous fetches. ---
git clone -q --no-tags "file://$origin" "$work/no-main"
git -C "$work/no-main" fetch -q --no-tags origin "$tags_refspec"
git -C "$work/no-main" update-ref -d refs/remotes/origin/main
place_scripts "$work/no-main"
git -C "$work/no-main" remote set-url origin "file://$work/no-origin"
for build in same first-rollout; do
  resolve "no-main-$build" no-main "$build"
  resolved "no-main-$build" "$(want "$build")" ||
    fail "a whole clone without origin/main did not resolve $build to $(want "$build") with origin unreachable" "no-main-$build"
done
resolve no-main-previous no-main previous
refused no-main-previous "lacks origin/main, and three attempts of git fetch" ||
  fail "a whole clone without origin/main, with origin unreachable, does not refuse previous naming origin/main" no-main-previous
printf 'PASS: a whole clone without origin/main resolves same and first-rollout with origin unreachable, and refuses previous naming origin/main\n'

# --- A whole clone: the reference, resolved with origin unreachable. ---
git clone -q --no-tags "file://$origin" "$work/whole"
git -C "$work/whole" fetch -q --no-tags origin "$tags_refspec"
place_scripts "$work/whole"
git -C "$work/whole" remote set-url origin "file://$work/no-origin"
for build in previous first-rollout; do
  resolve "whole-$build" whole "$build"
  resolved "whole-$build" "$(want "$build")" || fail "a whole clone did not resolve $build to $(want "$build")" "whole-$build"
done
printf 'PASS: a whole clone resolves previous and first-rollout with origin unreachable, so it fetches nothing\n'

# --- A shallow clone whose cut is below the floor, holding every ref: nothing to fetch. ---
# The tags are fetched with no depth: a fetch at depth 1 of a tag whose commit the clone holds
# would move the cut up to that commit.
git clone -q --depth 5 --no-tags "file://$origin" "$work/deep"
git -C "$work/deep" fetch -q --no-tags origin "$tags_refspec"
place_scripts "$work/deep"
{ [[ "$(git -C "$work/deep" rev-parse --is-shallow-repository)" == true ]] &&
  git -C "$work/deep" merge-base --is-ancestor "$floor" "$newest"; } ||
  fail "the fixture clone deep is not shallow with the floor above its cut, so its case proves nothing"
git -C "$work/deep" remote set-url origin "file://$work/no-origin"
resolve deep-previous deep previous
resolved deep-previous "$newest" || fail "a shallow clone with every ref did not resolve previous to $newest with origin unreachable" deep-previous
printf 'PASS: a shallow clone whose cut is below the floor and that holds every ref resolves with origin unreachable, so it fetches nothing\n'

# --- Each shape that lacks refs: each build resolves as in the whole clone, and the refs come. ---
for shape in agent pod pull-request; do
  for build in previous first-rollout same; do
    name="$shape-$build"
    case "$shape" in
    agent) agent_clone "$name" ;;
    pod) by_sha_checkout "$name" --depth 1 ;;
    pull-request) by_sha_checkout "$name" --filter=blob:none ;;
    esac
    resolve "$name" "$name" "$build"
    resolved "$name" "$(want "$build")" ||
      fail "resolve $build in the $shape shape exited $status, not 0 with $(want "$build")" "$name"
    holds_refs "$name" || fail "resolve $build in the $shape shape left the checkout without a ref, or shallow" "$name"
  done
  printf 'PASS: resolve previous, first-rollout and same in the %s shape print what a whole clone resolves, and leave origin/main, the tags and a whole history\n' "$shape"
done

# --- An unpushed commit on HEAD, which origin lacks: the fetch leaves HEAD out. ---
agent_clone unpushed
git -C "$work/unpushed" commit -q --allow-empty -m unpushed
unpushed=$(git -C "$work/unpushed" rev-parse HEAD)
resolve unpushed-same unpushed same
resolved unpushed-same "$unpushed" ||
  fail "resolve same with an unpushed commit on HEAD exited $status, not 0 with $unpushed" unpushed-same
resolve unpushed-previous unpushed previous
resolved unpushed-previous "$newest" ||
  fail "resolve previous with an unpushed commit on HEAD exited $status, not 0 with $newest" unpushed-previous
printf 'PASS: with an unpushed commit on HEAD, a shallow clone resolves same and previous\n'

# --- A fetch whose first attempt fails: the second attempt fetches the refs. ---
# A git first on PATH fails the first fetch it is asked for and runs the real git for every other
# call, so the first attempt fails and the next one is a real fetch.
agent_clone retry
mkdir "$work/retry-bin"
cat >"$work/retry-bin/git" <<EOF
#!/usr/bin/env bash
for word in "\$@"; do
  if [[ "\$word" == fetch ]]; then
    if [[ ! -e "$work/retry-bin/failed" ]]; then
      : >"$work/retry-bin/failed"
      echo "stand-in git: this first fetch fails" >&2
      exit 1
    fi
    break
  fi
done
exec "$(command -v git)" "\$@"
EOF
chmod +x "$work/retry-bin/git"
status=0
PATH="$work/retry-bin:$PATH" "$work/retry/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/retry.out" 2>"$work/retry.err" || status=$?
resolved retry "$newest" || fail "resolve previous whose first fetch failed exited $status, not 0 with $newest" retry
{ grep -q '^dispatch-build-prepare: attempt 1 of 3 failed' "$work/retry.err" &&
  grep -q '^dispatch-build-prepare: fetched in [0-9]* s, attempt 2: ' "$work/retry.err"; } ||
  fail "resolve previous whose first fetch failed does not say attempt 1 failed and attempt 2 fetched" retry
holds_refs retry || fail "resolve previous whose first fetch failed left the checkout without a ref, or shallow" retry
printf 'PASS: a fetch whose first attempt fails is tried again, and the second attempt fetches the refs\n'

# --- A shallow clone whose origin is unreachable: dispatch-build-prepare's refusal, by name. ---
agent_clone offline
git -C "$work/offline" remote set-url origin "file://$work/no-origin"
resolve offline offline previous
refused offline "lacks the history from the merge base of HEAD and origin/main down to legion-envoy-v30.11.0, and three attempts of git fetch --quiet --no-tags --filter=blob:none --unshallow origin +refs/heads/main:refs/remotes/origin/main '$tags_refspec' failed" ||
  fail "resolve previous in a shallow clone with no origin does not refuse naming the missing history and the fetch" offline
printf 'PASS: a shallow clone whose origin is unreachable is refused by name, with the missing history and the fetch tried three times\n'

# --- An origin that serves main and no release tag: the tag still missing is refused by name. ---
git clone -q --bare --no-tags "file://$origin" "$work/tagless.git"
git -C "$work/tagless.git" config uploadpack.allowFilter true
by_sha_checkout tagless --filter=blob:none
git -C "$work/tagless" remote set-url origin "file://$work/tagless.git"
resolve tagless tagless previous
refused tagless "still lacks the tag legion-envoy-v30.11.0 after git fetch" ||
  fail "resolve previous with an origin that serves no release tag does not refuse naming the tags still missing" tagless
grep -qF "does not serve them" "$work/tagless.err" ||
  fail "resolve previous with an origin that serves no release tag does not say origin does not serve them" tagless
printf 'PASS: a checkout whose origin serves no release tag is refused by name after the fetch\n'

# --- A resolve that starts while another holds the history lock waits for it. ---
# This test holds the lock as a first resolve would, with origin already unreachable, and starts a
# resolve with a flock first on its PATH that marks that it was called, then runs the real flock.
# Once the mark is there, the resolve is at its lock, which this test holds, so it cannot read the
# refs before this test fetches them, from the origin's path, as the first resolve's fetch would.
# Then this test lets go: the waiting resolve passes only by reading the refs again under the lock
# and fetching nothing. A resolve that took no lock never makes the mark, and fails at the
# unreachable origin. No reading of the lock table, which a mount or a pid namespace can hide. The
# resolve gets descriptor 8 closed: a copy of the held descriptor would keep this test's lock.
agent_clone locked
lock="$(git -C "$work/locked" rev-parse --path-format=absolute --git-common-dir)/dispatch-build-history.lock"
git -C "$work/locked" remote set-url origin "file://$work/no-origin"
mkdir "$work/flock-bin"
printf '#!/bin/sh\n: >"%s"\nexec "%s" "$@"\n' "$work/flock-called" "$(command -v flock)" >"$work/flock-bin/flock"
chmod +x "$work/flock-bin/flock"
exec 8>"$lock"
flock 8
PATH="$work/flock-bin:$PATH" "$work/locked/packages/envoy/scripts/dispatch-build-prepare.sh" resolve previous \
  >"$work/locked-waiter.out" 2>"$work/locked-waiter.err" 8>&- &
waiter=$!
# A bound against a hang, counted in polls of 50 ms (60 s at most). The PASS line prints the polls
# the mark took; PR #10958 gives the measured runs that set the bound.
marked=
polls=0
while ((polls < 1200)); do
  if [[ -e "$work/flock-called" ]]; then
    marked=1
    break
  fi
  kill -0 "$waiter" 2>/dev/null || break
  sleep 0.05
  polls=$((polls + 1))
done
if [[ -z "$marked" ]]; then
  exec 8>&-
  wait "$waiter" || true
  fail "a resolve that lacks refs did not wait for the history lock" locked-waiter
fi
git -C "$work/locked" fetch -q --no-tags --unshallow "file://$origin" \
  '+refs/heads/main:refs/remotes/origin/main' "$tags_refspec" 8>&-
exec 8>&-
status=0
wait "$waiter" || status=$?
[[ "$status" -eq 0 && "$(<"$work/locked-waiter.out")" == "$newest" ]] ||
  fail "a resolve that started while another held the history lock exited $status, not 0 with $newest" locked-waiter
! grep -qE '^dispatch-build-prepare: (attempt [0-9]|fetched in )' "$work/locked-waiter.err" ||
  fail "a resolve that waited for the history lock fetched, though the refs were there once it held the lock" locked-waiter
printf 'PASS: a resolve that starts while another holds the history lock waits, then finds the refs and fetches nothing (it reached the lock after %d polls of 50 ms)\n' "$polls"
