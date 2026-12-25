#!/usr/bin/env bash
set -euo pipefail
unset TAR_OPTIONS

usage() {
  printf 'usage: %s (--commit <sha|tag> | --previous-release) (--out <dir> [--receipt <file>] | --resolve)\n       %s --commit <sha> --archive <tar> [--node-modules <tar>] [--web-only] --out <dir> [--receipt <file>]\n       %s --commit <sha|tag> --repo <git-dir> --web-only --out <dir> [--receipt <file>]\n' "$0" "$0" "$0" >&2
  exit 2
}

# shellcheck source=packages/envoy/scripts/build-dispatch-archive.sh
source "$(dirname "${BASH_SOURCE[0]}")/build-dispatch-archive.sh"

commit=
previous_release=
resolve=
web_only=
repo=
archive=
node_modules=
out=
receipt=
while (($# > 0)); do
  case "$1" in
  --commit)
    (($# >= 2)) || usage
    commit=$2
    shift 2
    ;;
  --previous-release)
    previous_release=1
    shift
    ;;
  --resolve)
    resolve=1
    shift
    ;;
  --web-only)
    web_only=1
    shift
    ;;
  --repo)
    (($# >= 2)) || usage
    repo=$2
    shift 2
    ;;
  --archive)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    archive=$2
    shift 2
    ;;
  --node-modules)
    (($# >= 2)) && [[ -n "$2" ]] || usage
    node_modules=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) || usage
    out=$2
    shift 2
    ;;
  --receipt)
    (($# >= 2)) || usage
    [[ -n "$2" ]] || usage
    receipt=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$out" && -z "$resolve" || -z "$out" && -n "$resolve" ]] || usage
[[ -n "$commit" && -z "$previous_release" || -z "$commit" && -n "$previous_release" ]] || usage
[[ -z "$previous_release" || -z "$repo" ]] || usage
[[ -z "$repo" || -z "$archive" ]] || usage
[[ -z "$repo" || -n "$web_only" ]] || usage
[[ -z "$resolve" || -z "$web_only" ]] || usage
[[ -z "$resolve" || -z "$receipt" ]] || usage
[[ -z "$resolve" || -z "$repo" ]] || usage
[[ -z "$resolve" || -z "$node_modules" ]] || usage
[[ -z "$resolve" || -z "$archive" ]] || usage

if [[ -z "$archive" || -z "$node_modules" ]]; then
  require_commands git
fi
if [[ -z "$resolve" ]]; then
  require_archive_commands
fi

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly release_floor=legion-envoy-v30.11.0
source_repo=${repo:-$root}
readonly source_repo

if [[ -n "$previous_release" ]]; then
  release_base=${DISPATCH_RELEASE_BASE:-origin/main}
  git -C "$root" rev-parse --verify --quiet "${release_base}^{commit}" >/dev/null ||
    fail "this repository has no release base $release_base. Fetch that base and the release tags, then run this script again."
  base=$(git -C "$root" merge-base HEAD "$release_base") || fail "HEAD and $release_base have no merge base."
  mapfile -t tags < <(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --merged "$base")
  ((${#tags[@]} > 0)) ||
    fail "no legion-envoy-v* tag is an ancestor of the merge base $base of HEAD and $release_base. Fetch the tags, then run this script again."
  commit=${tags[0]}
  note "the previous release is $commit (the newest legion-envoy-v* tag in the history of $base)"
fi

if [[ -n "$archive" ]]; then
  archive_commit
else
  sha=$(git -C "$source_repo" rev-parse --verify --quiet "$commit^{commit}") ||
    fail "$commit is not a commit of $source_repo."
  if [[ -z "$repo" ]]; then
    git -C "$root" merge-base --is-ancestor "$sha" HEAD ||
      fail "$commit ($sha) is not an ancestor of HEAD. Give a commit in the history of HEAD."
  fi
fi

if [[ -z "$web_only" && -z "$repo" && -z "$archive" ]]; then
  floor_sha=$(git -C "$root" rev-parse --verify --quiet "$release_floor^{commit}") ||
    fail "this repository has no tag $release_floor, the oldest release a build of this script may be. Fetch the tags, then run this script again."
  git -C "$root" merge-base --is-ancestor "$floor_sha" "$sha" ||
    fail "$commit ($sha) is older than the release $release_floor. The two-build tests need that release or later as the earlier build: it shares one database with this tree's build and writes the default assignee every project now requires (migration 20261111210103), serves on the socket the browser harness holds for it, and signs cookies with that run's shared dev sign-in key."
fi
if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi

prepare_output
if [[ -n "$archive" ]]; then
  extract_archive
else
  archive_git=$(mktemp -d) || fail "could not make a directory for the repository the archive of $sha is read from."
  trap 'rm -rf -- "$archive_git"' EXIT
  objects=$(git -C "$source_repo" rev-parse --path-format=absolute --git-path objects) ||
    fail "git could not name the object directory of $source_repo."
  archive_env=(GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1)
  [[ -z "${PATH+set}" ]] || archive_env+=("PATH=$PATH")
  env -i "${archive_env[@]}" git init -q --bare --template= "$archive_git" ||
    fail "git could not make the repository the archive of $sha is read from."
  printf '%s\n' "$objects" >"$archive_git/objects/info/alternates"
  promisors=()
  while read -r key value; do
    [[ "$value" == true ]] || continue
    key=${key#remote.}
    promisors+=("${key%.promisor}")
  done < <(git -C "$source_repo" config --type=bool --get-regexp '^remote\..+\.promisor$' || true)
  if promisor=$(git -C "$source_repo" config --get extensions.partialClone); then
    promisors+=("$promisor")
  fi
  for promisor in ${promisors[@]+"${promisors[@]}"}; do
    promisor_url=$(git -C "$source_repo" remote get-url "$promisor") ||
      fail "$source_repo fetches missing objects from the remote $promisor, which names no URL."
    for setting in "remote.$promisor.url=$promisor_url" "remote.$promisor.promisor=true"; do
      env -i "${archive_env[@]}" git --git-dir="$archive_git" config "${setting%%=*}" "${setting#*=}" ||
        fail "git could not set ${setting%%=*} in the repository the archive of $sha is read from."
    done
  done
  env -i "${archive_env[@]}" git --git-dir="$archive_git" archive "$sha" | tar -x -C "$out/src" ||
    fail "the archive of $sha did not extract into $out/src."
fi
build_archive
