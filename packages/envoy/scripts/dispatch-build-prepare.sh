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
# for a step, packages/envoy/scripts/dispatch-build-test.sh for a Go scenario). resolve, prepare and
# builder first fetch the refs of that history the checkout lacks (release_history), once their
# arguments are checked.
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

# The time each attempt of release_history's fetch may take before it is stopped, and tried again
# up to three attempts in all, as .github/scripts/fetch-main-history.sh tries its own copy of the
# fetch. A bound to stop a fetch that hangs, far above the fetch's measured time: on 2026-12-19, on
# a development box at a load average of 13,556 to 15,202, the fetch that makes a clone of main 50
# commits deep whole took 7.7, 9.0 and 10.9 s, and the one that gives a whole clone without
# origin/main or the tags those refs took 6.0 s. fetch-main-history.sh's 30 s is 3 times the slowest
# of those, too near for a loaded box; 300 s is 27 times.
readonly fetch_seconds=300

# git_read <git argument>...: git in the checkout, never fetching on its own. In a partial clone a
# read that names a missing commit would fetch it from origin rather than report it missing.
git_read() {
  GIT_NO_LAZY_FETCH=1 git -C "$here" "$@"
}

# history_gaps <floor tag> <use> [<first-rollout tag>]: each ref build-dispatch-build.sh reads to
# resolve the build <use> names that the checkout lacks, one per line, and nothing where it holds
# them all. Every build reads the floor release's tag and the history from HEAD down to the floor
# (each earlier build must descend from the floor and be in HEAD's history; a shallow cut above the
# floor hides that history, since git reads a commit beneath the cut as an ancestor of nothing).
# The previous release (<use> previous, with TWO_BUILDS_PREVIOUS unset) is the newest release in
# the history of HEAD's merge base with origin/main, so it reads origin/main, that merge base and
# the history from it down to the floor instead. The first-rollout build reads its tag by name.
# <use> is a build name, or commit for a build of a named commit (builder with its directory set).
history_gaps() {
  local floor=$1 use=$2 first_tag=${3:-} top=HEAD from=HEAD
  git_read rev-parse --verify --quiet "refs/tags/$floor^{commit}" >/dev/null || printf '%s\n' "the tag $floor"
  if [[ "$use" == previous && -z "${TWO_BUILDS_PREVIOUS:-}" ]]; then
    from="the merge base of HEAD and origin/main"
    if ! git_read rev-parse --verify --quiet refs/remotes/origin/main >/dev/null; then
      printf '%s\n' "origin/main"
      top=
    elif ! top=$(git_read merge-base HEAD refs/remotes/origin/main 2>/dev/null); then
      printf '%s\n' "a merge base of HEAD and origin/main"
      top=
    fi
  fi
  if [[ -n "$first_tag" ]]; then
    git_read rev-parse --verify --quiet "refs/tags/$first_tag^{commit}" >/dev/null || printf '%s\n' "the tag $first_tag"
  fi
  if [[ -n "$top" ]] && git_read rev-parse --verify --quiet "refs/tags/$floor^{commit}" >/dev/null; then
    git_read merge-base --is-ancestor "refs/tags/$floor" "$top" 2>/dev/null ||
      printf '%s\n' "the history from $from down to $floor"
  fi
}

# words <word>...: the words as a person would type them, each with a character a shell reads
# specially in single quotes.
words() {
  local word out=()
  for word in "$@"; do
    if [[ "$word" =~ ^[A-Za-z0-9_./:=+@,-]+$ ]]; then
      out+=("$word")
    else
      out+=("'$word'")
    fi
  done
  printf '%s' "${out[*]}"
}

# release_history <use>: where the checkout lacks a ref history_gaps names for <use>, fetch HEAD's
# and main's history and the release tags from origin, without their files: the fetch
# .github/scripts/fetch-main-history.sh makes in CI, less HEAD's sha, which origin lacks until
# HEAD is pushed (--unshallow, in a shallow checkout, deepens HEAD's history anyway). A checkout
# that holds every ref, as a CI leg's does after that script, fetches nothing, so no checkout that
# resolved the build before needs a network now. The two-build targets run at once on one
# checkout, so the second check and the fetch hold an exclusive flock of
# dispatch-build-history.lock in the repository's common directory (git rev-parse
# --git-common-dir), which every worktree of the clone shares; a run that waited reads the refs
# again and finds them. Each attempt of the fetch is bounded (fetch_seconds) and the fetch runs
# without the lock's descriptor, so a process git detaches (git maintenance) cannot hold the lock.
# A ref still missing after the fetch is refused by name.
release_history() {
  local use=$1 floor first_tag='' gaps tool common lock attempt start shallow fetched='' fetch=()
  floor=$(sed -n 's/^readonly release_floor=\(legion-envoy-v[0-9][0-9.]*\)$/\1/p' "$build_script") ||
    fail "could not read $build_script."
  [[ -n "$floor" && "$floor" != *$'\n'* ]] || fail "$build_script names no single release_floor."
  [[ "$use" != first-rollout ]] || first_tag=$(pin FIRST_ROLLOUT_TAG)
  gaps=$(history_gaps "$floor" "$use" "$first_tag")
  [[ -n "$gaps" ]] || return 0
  for tool in flock timeout; do
    command -v "$tool" >/dev/null ||
      fail "the checkout of $here lacks ${gaps//$'\n'/; }, and the command $tool, which the fetch of them needs, is missing. Install it (util-linux, coreutils) and run this again."
  done
  common=$(git -C "$here" rev-parse --path-format=absolute --git-common-dir) ||
    fail "git could not name the common directory of the checkout of $here."
  lock=$common/dispatch-build-history.lock
  note "the checkout of $here lacks ${gaps//$'\n'/; }; fetching them under $lock, unless a run that held the lock first already did"
  exec 9>"$lock" || fail "could not open the history lock $lock, so the fetch cannot wait for another two-build target's."
  flock 9 || fail "could not take the history lock $lock."
  gaps=$(history_gaps "$floor" "$use" "$first_tag")
  if [[ -n "$gaps" ]]; then
    for attempt in 1 2 3; do
      shallow=$(git -C "$here" rev-parse --is-shallow-repository) ||
        fail "git could not read whether the checkout of $here is shallow."
      fetch=(fetch --quiet --no-tags --filter=blob:none)
      [[ "$shallow" == false ]] || fetch+=(--unshallow)
      fetch+=(origin '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*')
      start=$SECONDS
      if timeout -k 5 "$fetch_seconds" git -C "$here" "${fetch[@]}" >&2 9>&-; then
        fetched=1
        note "fetched in $((SECONDS - start)) s, attempt $attempt: git $(words "${fetch[@]}")"
        break
      fi
      note "attempt $attempt of 3 failed or passed $fetch_seconds s, after $((SECONDS - start)) s: git $(words "${fetch[@]}")"
    done
    gaps=$(history_gaps "$floor" "$use" "$first_tag")
  fi
  exec 9>&-
  [[ -n "$gaps" ]] || return 0
  [[ -z "$fetched" ]] ||
    fail "the checkout of $here still lacks ${gaps//$'\n'/; } after git $(words "${fetch[@]}") succeeded: origin ($(git -C "$here" remote get-url origin 2>/dev/null || printf 'no URL')) does not serve them. Give the checkout an origin that holds main and the legion-envoy-v* tags, then run this again."
  fail "the checkout of $here lacks ${gaps//$'\n'/; }, and three attempts of git $(words "${fetch[@]}") failed (git's error is above). Make that fetch work, then run this again."
}

# known_build <build>: refuses a build name the commands do not know.
known_build() {
  case "$1" in previous | first-rollout | base | retry-rollback | rank-first | same) ;; *) usage ;; esac
}

resolve() {
  local commit tag resolved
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
  known_build "$1"
  release_history "$1"
  resolve "$1"
  ;;
prepare)
  (($# == 2)) || usage
  known_build "$1"
  release_history "$1"
  prepare "$1" "$2"
  ;;
builder)
  (($# == 1)) || usage
  # With its directory set, builder builds the commit its variable names, not the release.
  case "$1" in
  previous) [[ -z "${DISPATCH_PREVIOUS_BUILD:-}" ]] && use=previous || use=commit ;;
  first-rollout) [[ -z "${DISPATCH_FIRST_ROLLOUT_BUILD:-}" ]] && use=first-rollout || use=commit ;;
  *) usage ;;
  esac
  release_history "$use"
  builder "$1"
  ;;
*) usage ;;
esac
