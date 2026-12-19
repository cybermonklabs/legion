#!/usr/bin/env bash
# Prepares one earlier Dispatch build for a two-build target, in a directory of that target's own,
# with build-dispatch-build.sh beside it: the commit the build is resolved to, then a verified copy
# of a cache entry of that commit where the caller restored one, else the build itself.
#
#   packages/envoy/scripts/dispatch-build-prepare.sh resolve <build>
#   packages/envoy/scripts/dispatch-build-prepare.sh prepare <build> <dir>
#   packages/envoy/scripts/dispatch-build-prepare.sh builder <build>
#
# <build> names which build, and where its commit comes from:
#   previous       the previous release: the commit TWO_BUILDS_PREVIOUS names where it is set (a
#                  ci.yaml dispatch's two-builds-previous input, which release-envoy-listener.yaml
#                  sends at each new tag), else the newest legion-envoy-v* release in main's
#                  history (build-dispatch-build.sh --previous-release).
#   first-rollout  FIRST_ROLLOUT_COMMIT of dispatch-build-pins.txt; FIRST_ROLLOUT_TAG of that file
#                  must name the same commit, since the tag can move and the commit is the pin.
#   base           BASE_COMMIT of dispatch-build-pins.txt.
#   retry-rollback RETRY_ROLLBACK_COMMIT of dispatch-build-pins.txt, the keyed-write rollback build.
#   rank-first     RANK_FIRST_COMMIT of dispatch-build-pins.txt, a release that takes its project's
#                  board rank lock before the owner locks.
#   same           HEAD, this tree's own build.
#
# resolve prints the full sha, with every refusal build-dispatch-build.sh --resolve makes (in the
# history of HEAD, no older than its floor release), so a leg can key a cache entry by it before
# the build.
#
# prepare writes the build into <dir>, which must be absent or empty. Where DISPATCH_BUILD_CACHE
# names directories (a colon-separated list: the entries a leg restored of
# .github/workflows/ci-caches.yaml's dispatch-builds fill), it copies the first whose COMMIT names
# the resolved commit and lets build-dispatch-build.sh check the copy: the script leaves a complete
# build of that commit as it is and refuses anything else, and a refused copy is removed and built
# instead. A cache entry's key carries the hash of build-dispatch-build.sh, so a leg restores no
# entry an older script built. With no entry of the commit it builds. same never reads the cache:
# its commit is new in every run.
#
# builder is the step of //packages/envoy/scripts:dispatch_previous_build and
# :dispatch_first_rollout_build. Where the build's output variable is set (DISPATCH_PREVIOUS_BUILD,
# DISPATCH_FIRST_ROLLOUT_BUILD), it builds the commit of PREVIOUS_COMMIT or FIRST_ROLLOUT_COMMIT
# into that directory. Where it is unset, it prepares the build into $TEST_TMPDIR/dispatch-<build>,
# as prepare does.
#
# Run it from the checkout, never a runfiles copy: build-dispatch-build.sh reads git history from
# the repository its own path is in. A two-build target runs the checkout's copy (bazel/sh/checkout.sh
# for a step, packages/envoy/scripts/dispatch-build-test.sh for a Go scenario). That history must
# hold main's history and the release tags. A CI leg fetches them before its tests
# (.github/scripts/fetch-main-history.sh, which no test runs, since it can end every git process of
# the machine). Where the checkout is shallow, as an agent's clone or a test pod's is, resolve,
# prepare and builder first fetch that history themselves (whole_history): a shallow clone's
# history ends at a cut, and git reads a commit beneath the cut as an ancestor of nothing, so
# build-dispatch-build.sh would call each earlier build older than its floor release or outside
# the history of HEAD.
set -euo pipefail

usage() {
  printf 'usage: %s resolve <build> | prepare <build> <dir> | builder <build>\n  <build>: previous, first-rollout, base, retry-rollback, rank-first or same\n' "$0" >&2
  exit 2
}

fail() {
  printf 'dispatch-build-prepare: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'dispatch-build-prepare: %s\n' "$*" >&2
}

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
readonly here
readonly build_script=$here/build-dispatch-build.sh
readonly pins=$here/dispatch-build-pins.txt

# pin <name>: the one value dispatch-build-pins.txt gives <name>.
pin() {
  local values
  values=$(sed -n "s/^$1=//p" "$pins") || fail "could not read $pins."
  [[ -n "$values" && "$values" != *$'\n'* ]] || fail "$pins gives $1 no single value."
  printf '%s\n' "$values"
}

# commit_pin <name>: pin <name>, refused unless it is a full commit sha.
commit_pin() {
  local commit
  commit=$(pin "$1")
  [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || fail "$pins sets $1 to '$commit', not a full commit sha."
  printf '%s\n' "$commit"
}

# whole_history: where the checkout is shallow, fetch HEAD's and main's whole history and the
# release tags, without their files: the fetch .github/scripts/fetch-main-history.sh makes, less
# HEAD's sha, which origin lacks until HEAD is pushed (--unshallow deepens HEAD's history anyway).
# A whole checkout, as a CI leg's is after that script, fetches nothing. The two-build targets run
# at once on one checkout, so the check and the fetch run under an exclusive flock of
# dispatch-build-history.lock in the repository's common directory, and a run that waited reads
# the checkout again and finds it whole.
whole_history() {
  local shallow common
  shallow=$(git -C "$here" rev-parse --is-shallow-repository) ||
    fail "git could not read whether the checkout of $here is shallow."
  [[ "$shallow" == true ]] || return 0
  command -v flock >/dev/null ||
    fail "the checkout of $here is shallow, and the command flock, which keeps two-build targets from fetching its history at once, is missing. Install it (util-linux) and run this again."
  common=$(git -C "$here" rev-parse --path-format=absolute --git-common-dir) ||
    fail "git could not name the repository directory of the checkout of $here."
  note "the checkout of $here is shallow; making it whole under $common/dispatch-build-history.lock: fetching HEAD's and main's whole history and the release tags, without their files, unless a run that held the lock first already did"
  # A subshell whose status || tests runs without set -e, so each step names its own exit.
  (
    flock 9 || exit 1
    shallow=$(git -C "$here" rev-parse --is-shallow-repository) || exit 1
    [[ "$shallow" == true ]] || exit 0
    git -C "$here" fetch --quiet --no-tags --filter=blob:none --unshallow origin \
      '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*' >&2
  ) 9>"$common/dispatch-build-history.lock" ||
    fail "the checkout of $here is shallow, so git reads a commit beneath its cut as an ancestor of nothing, and the fetch of its whole history failed: git fetch --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'. Make that fetch work from origin, then run this again."
}

resolve() {
  local commit tag resolved
  whole_history
  case "$1" in
  previous)
    if [[ -n "${TWO_BUILDS_PREVIOUS:-}" ]]; then
      resolved=$("$build_script" --commit "$TWO_BUILDS_PREVIOUS" --resolve)
      note "the previous build is $TWO_BUILDS_PREVIOUS (TWO_BUILDS_PREVIOUS), commit $resolved"
      printf '%s\n' "$resolved"
    else
      "$build_script" --previous-release --resolve
    fi
    ;;
  first-rollout)
    commit=$(commit_pin FIRST_ROLLOUT_COMMIT)
    tag=$(pin FIRST_ROLLOUT_TAG)
    resolved=$("$build_script" --commit "$tag" --resolve)
    [[ "$resolved" == "$commit" ]] ||
      fail "the tag $tag names commit $resolved, but FIRST_ROLLOUT_COMMIT in $pins pins the first-rollout build to $commit, and firstRolloutRelease in packages/envoy/cmd/dispatch/twobuild_harness_test.go holds the same commit. Move the tag back to $commit, or change the pin in both places."
    printf '%s\n' "$commit"
    ;;
  base) "$build_script" --commit "$(commit_pin BASE_COMMIT)" --resolve ;;
  retry-rollback) "$build_script" --commit "$(commit_pin RETRY_ROLLBACK_COMMIT)" --resolve ;;
  rank-first) "$build_script" --commit "$(commit_pin RANK_FIRST_COMMIT)" --resolve ;;
  same) "$build_script" --commit HEAD --resolve ;;
  *) usage ;;
  esac
}

prepare() {
  local build=$1 dir=$2 sha entry entries=()
  sha=$(resolve "$build")
  if [[ -e "$dir" && -n "$(ls -A -- "$dir")" ]]; then
    fail "$dir is not empty. Give an absent or empty directory."
  fi
  if [[ "$build" != same && -n "${DISPATCH_BUILD_CACHE:-}" ]]; then
    IFS=: read -r -a entries <<<"$DISPATCH_BUILD_CACHE"
  fi
  for entry in ${entries[@]+"${entries[@]}"}; do
    [[ -n "$entry" && -f "$entry/COMMIT" && "$(<"$entry/COMMIT")" == "$sha" ]] || continue
    mkdir -p -- "$dir"
    cp -R -- "$entry/." "$dir/"
    if "$build_script" --commit "$sha" --out "$dir"; then
      note "copied the $build build ($sha) from the cache entry $entry into $dir"
      return 0
    fi
    note "the cache entry $entry holds no complete build of $sha; building it instead"
    rm -rf -- "$dir"
    break
  done
  "$build_script" --commit "$sha" --out "$dir"
}

builder() {
  local commit_variable out_variable
  case "$1" in
  previous) commit_variable=PREVIOUS_COMMIT out_variable=DISPATCH_PREVIOUS_BUILD ;;
  first-rollout) commit_variable=FIRST_ROLLOUT_COMMIT out_variable=DISPATCH_FIRST_ROLLOUT_BUILD ;;
  *) usage ;;
  esac
  if [[ -n "${!out_variable:-}" ]]; then
    [[ -n "${!commit_variable:-}" ]] || fail "$out_variable is set and $commit_variable is not: name the commit to build into it."
    whole_history
    exec "$build_script" --commit "${!commit_variable}" --out "${!out_variable}"
  fi
  : "${TEST_TMPDIR:?builder runs as a Bazel test, which sets TEST_TMPDIR, unless $out_variable names the directory}"
  prepare "$1" "$TEST_TMPDIR/dispatch-$1"
}

(($# > 0)) || usage
command=$1
shift
case "$command" in
resolve)
  (($# == 1)) || usage
  resolve "$1"
  ;;
prepare)
  (($# == 2)) || usage
  case "$1" in previous | first-rollout | base | retry-rollback | rank-first | same) ;; *) usage ;; esac
  prepare "$1" "$2"
  ;;
builder)
  (($# == 1)) || usage
  builder "$1"
  ;;
*) usage ;;
esac
