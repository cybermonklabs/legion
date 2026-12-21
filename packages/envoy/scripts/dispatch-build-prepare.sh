#!/usr/bin/env bash
# Prepares one earlier build for a two-build target, in a directory of that target's own, with the
# builders beside it: the commit the build is resolved to, then a verified copy of a cache entry of
# that build and commit where the caller restored one, else the build itself.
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
#   release-one-base, release-one-listener, release-one-daemon
#                  release 1's builds: the Dispatch build at RELEASE_ONE_BASE_COMMIT of
#                  dispatch-build-pins.txt, the edge listener at RELEASE_ONE_LISTENER_COMMIT and the
#                  Legion daemon at RELEASE_ONE_DAEMON_COMMIT, the last two built by
#                  build-release-one-binary.sh. A pin names a commit of main, so resolve refuses one
#                  outside the history of the release base (LEGION_BASE_SHA where it is set, else
#                  origin's main) unless DISPATCH_RELEASE_ONE_INTERIM is set, which only a development
#                  run of an interim pin sets and no CI workflow does.
# The other pinned builds (the base release, the keyed-write rollback build, the rank-first build)
# and this tree's own are Bazel outputs a cacheable target holds (packages/envoy/scripts/defs.bzl),
# never prepared here. Release 1's three are prepared here and not held: the listener and the
# daemon are no Dispatch builds, the only builds dispatch_release_build makes, and a release-1 pin
# can name a commit main does not hold yet, which dispatch_release_source refuses.
#
# resolve prints the full sha, with every refusal build-dispatch-build.sh --resolve makes (in the
# history of HEAD, no older than its floor release), so a leg can key a cache entry by it before
# the build.
#
# prepare writes the build into <dir>, which must be absent or empty. Where DISPATCH_BUILD_CACHE
# names directories (a colon-separated list: the entries a leg restored of
# .github/workflows/ci-caches.yaml's dispatch-builds fill), it copies the first that is an entry of
# this build, a directory named dispatch-<build>, as the restores name each build's entry, and whose
# COMMIT names the resolved commit: the base and the listener share one pin, so a commit alone does
# not say which build an entry holds. It lets the build's builder (build-dispatch-build.sh, or
# build-release-one-binary.sh for the listener and the daemon) check the copy: the builder leaves a
# complete build of that commit as it is and refuses anything else, and a refused copy is removed
# and built instead. A cache entry's key carries the hash of its builder, so a leg restores no entry
# an older builder built. With no entry of the build and commit it builds.
#
# builder is the step of //packages/envoy/scripts:dispatch_previous_build and
# :dispatch_first_rollout_build. Where the build's output variable is set (DISPATCH_PREVIOUS_BUILD,
# DISPATCH_FIRST_ROLLOUT_BUILD), it builds the commit of PREVIOUS_COMMIT or FIRST_ROLLOUT_COMMIT
# into that directory. Where it is unset, it prepares the build into $TEST_TMPDIR/dispatch-<build>,
# as prepare does.
#
# Run it from the checkout, never a runfiles copy: build-dispatch-build.sh reads git history from
# the repository its own path is in. A two-build target runs the checkout's copy (bazel/sh/checkout.sh
# for a step, packages/envoy/scripts/dispatch-build-test.sh for a Go scenario). Once their
# arguments are checked, resolve, prepare and builder read origin's release tags, and origin's main
# unless LEGION_BASE_SHA names the release base, and fetch what the checkout lacks
# (release_history); an origin they cannot read is refused, even when the checkout lacks nothing.
set -euo pipefail
# prepare reads resolve's sha through a command substitution, where bash otherwise turns errexit
# off: a refused build-dispatch-build.sh --resolve then ran on into resolve's next lines and printed
# a second, false refusal ("the tag … names commit , but …").
shopt -s inherit_errexit

usage() {
  printf 'usage: %s resolve <build> | prepare <build> <dir> | builder <build>\n  <build>: previous, first-rollout, release-one-base, release-one-listener or release-one-daemon\n' "$0" >&2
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
readonly release_one_builder=$here/build-release-one-binary.sh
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

# The time each attempt of release_history's ls-remote and fetch may take before it is stopped,
# and tried again up to three attempts in all, as .github/scripts/fetch-main-history.sh tries its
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

# compare_refs: compare local refs against the remote snapshot in remote_refs. Write each changed
# refspec into refspecs. Refuse a local-only release tag: deleting it would discard a local ref,
# while leaving it would let a release origin does not advertise influence the choice.
compare_refs() {
  local oid ref want local_ref local_oid local_lines
  local -A local_refs=()
  refspecs=()
  local_lines=$(git_read for-each-ref --format='%(objectname) %(refname)' \
    refs/dispatch-build/main 'refs/tags/legion-envoy-v*') ||
    fail "git could not read the checkout's main and release refs."
  while read -r oid ref; do
    [[ -n "$oid" ]] || continue
    local_refs["$ref"]=$oid
    if [[ "$ref" == refs/tags/legion-envoy-v* && -z "${remote_tags[$ref]+present}" ]]; then
      fail "local release tag $ref is not advertised by origin; refusing to delete it or select it as a release."
    fi
  done <<<"$local_lines"
  while read -r oid ref; do
    [[ -n "$oid" ]] || continue
    case "$ref" in
    refs/heads/main) local_ref=refs/dispatch-build/main want=$oid ;;
    refs/tags/legion-envoy-v*) local_ref=$ref want=$ref ;;
    *) fail "origin advertised an unexpected ref $ref." ;;
    esac
    local_oid=${local_refs[$local_ref]:-}
    [[ "$local_oid" == "$oid" ]] || refspecs+=("+$want:$local_ref")
  done <<<"$remote_refs"
}

# words <word>...: the words as a person would type them into a shell (printf %q).
words() {
  local typed
  printf -v typed '%q ' "$@"
  printf '%s' "${typed% }"
}

# git_failure <stderr file> <status>: report common Git failures without reproducing a URL or
# credential from Git's message. Unknown failures retain their exit status but not their text.
git_failure() {
  local file=$1 status=$2
  if [[ "$status" == 124 || "$status" == 137 ]]; then
    printf 'the remote command timed out'
  elif grep -qiE 'could not resolve host|name or service not known|temporary failure in name resolution' "$file"; then
    printf 'DNS lookup failed'
  elif grep -qiE 'authentication failed|permission denied \(publickey\)|could not read username|access denied|returned error: (401|403)' "$file"; then
    printf 'authentication or access was refused'
  elif grep -qiE 'not our ref|unadvertised object|no such remote ref|could not find remote ref' "$file"; then
    printf 'the remote did not provide a requested ref'
  elif grep -qiE 'cannot lock ref|unable to create.*\.lock|another git process' "$file"; then
    printf 'Git reported a lock conflict'
  elif grep -qiE 'repository .* not found|does not appear to be a git repository' "$file"; then
    printf 'the remote repository was not found or is inaccessible'
  elif grep -qiE 'connection timed out|connection refused|failed to connect' "$file"; then
    printf 'the network connection failed'
  else
    printf 'Git exited %s; its diagnostic is suppressed to protect credentials' "$status"
  fi
}

# Preserve CI's comparison base: with LEGION_BASE_SHA, use that ancestor and query only the tags.
# Otherwise, compare origin's main with the private ref refs/dispatch-build/main, never with or
# into refs/remotes/origin/main. The build script receives the chosen base through
# DISPATCH_RELEASE_BASE. Under the common-directory lock, fetch differing refs and recheck against
# one origin snapshot. Common Git failures are classified without reproducing credentials.
release_history() {
  local tool common lock attempt start shallow promisor fetched='' remote_refs='' remote_read='' oid ref main_seen='' tags_seen='' first_tag='' error_file error_status last_error=''
  local refspecs=() fetch=() query=('refs/tags/legion-envoy-v*')
  local -A remote_tags=()
  if [[ -z "${LEGION_BASE_SHA:-}" ]]; then
    query=(refs/heads/main "${query[@]}")
  fi
  for tool in flock timeout; do
    command -v "$tool" >/dev/null || fail "the command $tool is necessary to check origin's refs. Install it and run this again."
  done
  common=$(git -C "$here" rev-parse --path-format=absolute --git-common-dir) ||
    fail "git could not name the common directory of the checkout of $here."
  lock=$common/dispatch-build-history.lock
  exec 9>"$lock" || fail "could not open the history lock $lock."
  flock 9 || fail "could not take the history lock $lock."
  error_file=$(mktemp "${TMPDIR:-/tmp}/dispatch-build-git.XXXXXX") ||
    fail "could not create a private file for Git's error."
  trap 'rm -f -- "$error_file"' EXIT
  for attempt in 1 2 3; do
    if remote_refs=$(timeout -k 5 "$fetch_seconds" git -C "$here" ls-remote --refs origin \
      "${query[@]}" 2>"$error_file" 9>&-); then
      remote_read=1
      break
    else
      error_status=$?
      last_error=$(git_failure "$error_file" "$error_status")
    fi
    note "attempt $attempt of 3 could not read origin's refs: $last_error."
  done
  [[ -n "$remote_read" ]] || fail "could not read main and release tags from origin: $last_error."
  while read -r oid ref; do
    [[ -n "$oid" ]] || continue
    [[ "$oid" =~ ^[0-9a-f]{40,64}$ ]] || fail "origin advertised a malformed object ID for $ref."
    case "$ref" in
    refs/heads/main) main_seen=$oid ;;
    refs/tags/legion-envoy-v*)
      remote_tags["$ref"]=1
      tags_seen=1
      [[ -n "$first_tag" ]] || first_tag=$ref
      ;;
    *) fail "origin advertised an unexpected ref $ref." ;;
    esac
  done <<<"$remote_refs"
  [[ -n "${LEGION_BASE_SHA:-}" || -n "$main_seen" ]] || fail "origin did not advertise refs/heads/main."
  [[ -n "$tags_seen" ]] || fail "origin did not advertise any legion-envoy-v* release tags."
  compare_refs
  shallow=$(git_read rev-parse --is-shallow-repository) ||
    fail "git could not read whether the checkout of $here is shallow."
  if [[ "$shallow" == true ]] || ((${#refspecs[@]} > 0)); then
    # An unshallow fetch needs a ref even when every advertised ref is already present. In CI
    # fetch a tag, never main; otherwise use the private main ref.
    if [[ "$shallow" == true && ${#refspecs[@]} -eq 0 ]]; then
      if [[ -n "${LEGION_BASE_SHA:-}" ]]; then
        refspecs+=("+$first_tag:$first_tag")
      else
        refspecs+=("+$main_seen:refs/dispatch-build/main")
      fi
    fi
    promisor=$(git_read config --bool --get remote.origin.promisor) || promisor=false
    if [[ "$promisor" != true && "$shallow" == true ]]; then
      note "the checkout is shallow and not a partial clone of origin: the fetch makes it one, so git leaves out the files of older commits and fetches each from origin when it is read."
    fi
    for attempt in 1 2 3; do
      # Disable origin's configured refmap: without this, Git also updates its tracking ref
      # refs/remotes/origin/main when it fetches main into our private ref.
      fetch=(fetch --quiet --no-tags --refmap=)
      shallow=$(git_read rev-parse --is-shallow-repository) ||
        fail "git could not read whether the checkout of $here is shallow."
      [[ "$shallow" == false ]] || fetch+=(--unshallow)
      # A blob-less fetch into a clone that is not partial makes it partial: git records
      # remote.origin.promisor and partialclonefilter, and every later fetch leaves files out.
      # Fetch without files only into a partial clone, or into a shallow one, whose missing
      # history would otherwise bring every file of every commit.
      [[ "$promisor" != true && "$shallow" == false ]] || fetch+=(--filter=blob:none)
      fetch+=(origin "${refspecs[@]}")
      start=$SECONDS
      if timeout -k 5 "$fetch_seconds" git -C "$here" "${fetch[@]}" >/dev/null 2>"$error_file" 9>&-; then
        fetched=1
        note "fetched in $((SECONDS - start)) s, attempt $attempt: git $(words "${fetch[@]}")"
        break
      else
        error_status=$?
        last_error=$(git_failure "$error_file" "$error_status")
      fi
      note "attempt $attempt of 3 failed after $((SECONDS - start)) s: $last_error."
    done
    [[ -n "$fetched" ]] || fail "three attempts to fetch the changed refs from origin failed: $last_error."
    compare_refs
    shallow=$(git_read rev-parse --is-shallow-repository) ||
      fail "git could not read whether the checkout of $here is shallow."
    [[ "$shallow" == false && ${#refspecs[@]} -eq 0 ]] ||
      fail "the checkout still lacks the origin refs or complete history after the fetch: shallow=$shallow; differing refspecs: $(words "${refspecs[@]}")."
  fi
  if [[ -n "${LEGION_BASE_SHA:-}" ]]; then
    # A shallow cut can hide the pinned ancestor, so validate only after unshallowing.
    release_base=$(git_read rev-parse --verify --quiet "${LEGION_BASE_SHA}^{commit}") ||
      fail "the checkout does not hold the CI change base LEGION_BASE_SHA."
    git_read merge-base --is-ancestor "$release_base" HEAD ||
      fail "the CI change base LEGION_BASE_SHA is not an ancestor of HEAD."
  else
    release_base=$(git_read rev-parse --verify --quiet 'refs/dispatch-build/main^{commit}') ||
      fail "the private release base is not a commit."
    [[ "$release_base" == "$main_seen" ]] ||
      fail "the private release base changed after the origin snapshot."
  fi
  exec 9>&-
  rm -f -- "$error_file"
  trap - EXIT
}

# known_build <build>: refuses a build name the commands do not know.
known_build() {
  case "$1" in previous | first-rollout | release-one-base | release-one-listener | release-one-daemon) ;; *) usage ;; esac
}

# release_one_commit <build>: the pin of one of release 1's builds, with build-dispatch-build.sh
# --resolve's refusals, refused outside the history of the release base, as dispatch_release_source
# refuses a pin that is no commit of main, unless DISPATCH_RELEASE_ONE_INTERIM admits it. With
# LEGION_BASE_SHA set, release_history fetches no main, so the release base is that commit.
release_one_commit() {
  local name=${1#release-one-} resolved
  name=RELEASE_ONE_${name^^}_COMMIT
  resolved=$(commit_pin "$name")
  resolved=$("$build_script" --commit "$resolved" --resolve)
  if ! git_read merge-base --is-ancestor "$resolved" "$release_base"; then
    [[ -n "${DISPATCH_RELEASE_ONE_INTERIM:-}" ]] ||
      fail "$name ($resolved) is not in the history of the release base $release_base (LEGION_BASE_SHA where it is set, else origin's main): a release-1 pin names a commit of main. Only a development run of an interim pin sets DISPATCH_RELEASE_ONE_INTERIM to take it."
    note "$name ($resolved) is not in the history of the release base $release_base; DISPATCH_RELEASE_ONE_INTERIM takes it for this development run"
  fi
  printf '%s\n' "$resolved"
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
      DISPATCH_RELEASE_BASE="$release_base" "$build_script" --previous-release --resolve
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
  release-one-base | release-one-listener | release-one-daemon) release_one_commit "$1" ;;
  *) usage ;;
  esac
}

# builder_of <build>: sets builder to the command that builds <build>, less its --commit and --out.
builder_of() {
  case "$1" in
  release-one-listener) builder=("$release_one_builder" listener) ;;
  release-one-daemon) builder=("$release_one_builder" daemon) ;;
  *) builder=("$build_script") ;;
  esac
}

prepare() {
  local build=$1 dir=$2 sha entry name entries=() builder=()
  sha=$(resolve "$build")
  builder_of "$build"
  if [[ -e "$dir" && -n "$(ls -A -- "$dir")" ]]; then
    fail "$dir is not empty. Give an absent or empty directory."
  fi
  if [[ -n "${DISPATCH_BUILD_CACHE:-}" ]]; then
    IFS=: read -r -a entries <<<"$DISPATCH_BUILD_CACHE"
  fi
  for entry in ${entries[@]+"${entries[@]}"}; do
    name=${entry%/}
    name=${name##*/}
    [[ -n "$entry" && "$name" == "dispatch-$build" && -f "$entry/COMMIT" && "$(<"$entry/COMMIT")" == "$sha" ]] || continue
    mkdir -p -- "$dir"
    cp -R -- "$entry/." "$dir/"
    if "${builder[@]}" --commit "$sha" --out "$dir"; then
      note "copied the $build build ($sha) from the cache entry $entry into $dir"
      return 0
    fi
    note "the cache entry $entry holds no complete build of $sha; building it instead"
    rm -rf -- "$dir"
    break
  done
  "${builder[@]}" --commit "$sha" --out "$dir"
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
  release_history
  resolve "$1"
  ;;
prepare)
  (($# == 2)) || usage
  known_build "$1"
  release_history
  prepare "$1" "$2"
  ;;
builder)
  (($# == 1)) || usage
  case "$1" in previous | first-rollout) ;; *) usage ;; esac
  release_history
  builder "$1"
  ;;
*) usage ;;
esac
