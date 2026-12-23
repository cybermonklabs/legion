#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage() {
  printf 'usage: %s resolve <build> | prepare <build> <dir>\n  <build>: previous, first-rollout, release-one-base or release-one-listener\n' "$0" >&2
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

pin() {
  local values
  values=$(sed -n "s/^$1=//p" "$pins") || fail "could not read $pins."
  [[ -n "$values" && "$values" != *$'\n'* ]] || fail "$pins gives $1 no single value."
  printf '%s\n' "$values"
}

commit_pin() {
  local commit
  commit=$(pin "$1")
  [[ "$commit" =~ ^[0-9a-f]{40}$ ]] || fail "$pins sets $1 to '$commit', not a full commit sha."
  printf '%s\n' "$commit"
}

readonly fetch_seconds=300

git_read() {
  GIT_NO_LAZY_FETCH=1 git -C "$here" "$@"
}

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

words() {
  local typed
  printf -v typed '%q ' "$@"
  printf '%s' "${typed% }"
}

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
      fetch=(fetch --quiet --no-tags --refmap=)
      shallow=$(git_read rev-parse --is-shallow-repository) ||
        fail "git could not read whether the checkout of $here is shallow."
      [[ "$shallow" == false ]] || fetch+=(--unshallow)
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

known_build() {
  case "$1" in previous | first-rollout | release-one-base | release-one-listener) ;; *) usage ;; esac
}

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
  release-one-base | release-one-listener) release_one_commit "$1" ;;
  *) usage ;;
  esac
}

prepare() {
  local build=$1 dir=$2 sha entry name entries=() builder=()
  sha=$(resolve "$build")
  builder=("$build_script")
  [[ "$build" != release-one-listener ]] || builder+=(--listener)
  if [[ -e "$dir" && -n "$(ls -A -- "$dir")" ]]; then
    fail "$dir is not empty. Give an absent or empty directory."
  fi
  if [[ -n "${DISPATCH_BUILD_CACHE:-}" ]]; then
    IFS=: read -r -a entries <<<"$DISPATCH_BUILD_CACHE"
  fi
  for entry in ${entries[@]+"${entries[@]}"}; do
    name=${entry%/}
    name=${name##*/}
    [[ -n "$entry" && -f "$entry/COMMIT" && "$(<"$entry/COMMIT")" == "$sha" ]] || continue
    [[ "$build" != release-one-* || "$name" == "dispatch-$build" ]] || continue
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
*) usage ;;
esac
