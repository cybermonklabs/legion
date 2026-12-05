#!/usr/bin/env bash
# Builds one Dispatch build from a commit of this repository into a directory: the server, its web
# app, its `dispatch` command, and the test data the two-build test (cmd/dispatch/twobuild_*_test.go,
# `go test -tags twobuild`) reads from it. It makes no worktree or branch. The server and its web
# app take the steps the commit's image build takes (packages/envoy/docker/Dockerfile): the
# contracts' Go codegen, `bun run build:web` (stamped with the commit, DISPATCH_BUILD=<sha>, so one
# commit builds the same web app wherever it runs), and `go build` of ./cmd/dispatch with
# `-X main.buildCommit` (plus `bun install --frozen-lockfile` in archive mode). The script adds
# `-buildvcs=false`, so a build in the checkout carries no VCS stamp either, as the archive copy's
# and the image's carry none: neither holds a .git. The image does not build the `dispatch`
# command: the script builds the contracts bundle, then runs the commit's own
# build-dispatch-cli.sh. `go build` runs with `GOTOOLCHAIN=auto`, so a commit that needs another Go
# toolchain gets it.
#
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --out <dir>
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --out <dir>
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --resolve
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve
#
# --previous-release builds the newest legion-envoy-v* tag that is an ancestor of
# `git merge-base HEAD origin/main`: the release production ran before this branch. --commit HEAD
# builds the current branch. Put <dir> under $TMPDIR. <dir> must be absent or empty, or hold a
# complete build of the same commit, which the script then leaves as it is. --resolve builds
# nothing: it makes the same refusals, prints the mode note to standard error, and prints only the
# full sha on standard output, so a caller can key a cache of <dir> by it before the build (CI's
# dispatch-two-builds job).
#
# Two modes decide where the build runs, chosen after the refusals and reported in one note:
# - Checkout mode runs in the repository checkout itself, with no `git archive` and no second
#   `bun install`. The script takes it only when all three hold: the resolved commit equals `HEAD`,
#   `git status --porcelain` prints nothing (no staged, unstaged, or untracked non-ignored file),
#   and `node_modules` is a directory at the repository root. Building in the checkout avoids a
#   second install and lets a later `go test -tags twobuild ./cmd/dispatch` in the checkout reuse
#   the compiled server packages from Go's build cache: Go keys each compile made without
#   -trimpath on its package's directory, so a compile in the archive copy is not one `go test` in
#   the checkout can reuse, and -trimpath would not help, since it adds itself to each compile's
#   key and `go test` compiles without it. The script never mutates git state; after the build,
#   `git status --porcelain` must still print nothing, or the script fails, names each changed path
#   with its status code, restores nothing itself, and writes no COMMIT. Restore a tracked path with
#   `git checkout HEAD -- <path>`, and remove an untracked one (`??`).
# - Archive mode runs in every other case (a commit other than HEAD, a dirty working tree, or no
#   `node_modules`; at HEAD the note names each condition that failed). It extracts `git archive`
#   into <dir>/src, runs `bun install --frozen-lockfile` there, runs the same build steps, copies
#   the parts out, and removes <dir>/src before writing COMMIT, so a cache of <dir> holds the build
#   alone.
#
# <dir> then holds:
#   envoy-dispatch                    the server, built with -X main.buildCommit=<sha>
#   web/                              the web app (packages/dispatch/web/dist), DISPATCH_WEB_DIST
#   dispatch.js                       the `dispatch` command bundle, run as `bun dispatch.js`
#   pmdoc/testdata/corpus/            the commit's document corpus
#   pmdoc/schema/blocks.json          the commit's block manifest (its schema version)
#   text/testdata/                    the commit's reference-form fixtures
#   COMMIT                            the full sha, written last: a directory with it is complete
#
# The refusals: a commit that is not an ancestor of HEAD, and a commit older than the release
# legion-envoy-v30.11.0, the oldest build the two-build harness can boot beside this tree. That
# release carries migration 0117, from which two builds share one database, and migration
# 20261111210103, after which a project must name a default assignee, which an older build does not
# write when it creates one (cmd/dispatch/README.md, "Database migrations"); it serves on a socket
# handed to it (DISPATCH_LISTEN_FD), which the browser suite's harness holds for it; and it knows
# DISPATCH_DEV_SIGNIN_SHARED_KEY, the one cookie key that run gives both of its servers
# (packages/dispatch/e2e/run-server.sh). A row that asserts a newer feature holds only beside a
# previous build that has the feature. The default previous build has it (--previous-release, the
# newest release in main's history), and so does release_publish's dispatch (the release before
# each tag). A dispatch that names an older build can fail such rows on a version gap. Beside
# edb69e0d (legion-envoy-v30.20.2), for example, TestTwoBuildsAnswerEachOthersCLI is refused
# `json: unknown field "new_document"`, TestAStagedElementIsCreatableOnlyAfterAReleaseThatReadsIt
# finds elements this tree creates that that build's manifest does not declare, and
# TestTwoBuildsReadAndEditEachOthersDocuments waits until the test binary's deadline for an answer
# that build does not carry over.
set -euo pipefail

usage() {
  printf 'usage: %s (--commit <sha|tag> | --previous-release) (--out <dir> | --resolve)\n' "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
}

join_by() {
  local sep=$1
  shift
  local result=$1
  shift
  local item
  for item in "$@"; do
    result+="${sep}${item}"
  done
  printf '%s' "$result"
}

# dirty_paths [limit]: prints the paths `git status --porcelain` lists in the checkout, each with
# its status code, comma-joined, and nothing for a clean checkout. Given a limit, it prints that
# many and counts the rest as "(and N more)".
dirty_paths() {
  local limit=${1:-} status
  status=$(git -C "$root" status --porcelain) || return
  [[ -n "$status" ]] || return 0
  local -a lines
  mapfile -t lines <<<"$status"
  if [[ -n "$limit" ]] && ((${#lines[@]} > limit)); then
    printf '%s (and %d more)' "$(join_by ', ' "${lines[@]:0:limit}")" $((${#lines[@]} - limit))
  else
    join_by ', ' "${lines[@]}"
  fi
}

build_parts() {
  local tree=$1

  (cd -- "$tree/packages/contracts" && bun run gen:go && bun run build) ||
    fail "the contracts build (gen:go, build) of $sha failed."
  # The web app is stamped with the commit it builds from (`__DISPATCH_BUILD__` in
  # packages/dispatch/web/vite.config.ts, which reads DISPATCH_BUILD before GITHUB_SHA and the
  # clock), so a build of one commit has the same bytes wherever it runs, and no build of an earlier
  # commit carries the stamp of the run that builds it, which this tree's own dashboard carries too.
  (cd -- "$tree/packages/dispatch" && DISPATCH_BUILD="$sha" bun run build:web) || fail "the web build (bun run build:web) of $sha failed."
  [[ -f "$tree/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $sha wrote no web/dist/index.html."
  cp -R -- "$tree/packages/dispatch/web/dist" "$out/web"
  local cli_script=$tree/packages/envoy-client/scripts/build-dispatch-cli.sh
  [[ -f "$cli_script" ]] ||
    fail "$sha has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
  bash "$cli_script" "$out" || fail "the dispatch command bundle of $sha failed to build."

  # -buildvcs=false: no VCS stamp, as the archive copy and the image hold no .git to stamp from.
  (cd -- "$tree/packages/envoy" &&
    GOTOOLCHAIN=auto go build -buildvcs=false -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch) ||
    fail "go build ./cmd/dispatch of $sha failed."

  local dispatch_dir=$tree/packages/envoy/internal/dispatch
  mkdir -p -- "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
  cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"
  cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$out/pmdoc/schema/blocks.json"
  cp -R -- "$dispatch_dir/text/testdata" "$out/text/testdata"
}

commit=
previous_release=
resolve=
out=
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
  --out)
    (($# >= 2)) || usage
    out=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$out" && -z "$resolve" || -z "$out" && -n "$resolve" ]] || usage
[[ -n "$commit" && -z "$previous_release" || -z "$commit" && -n "$previous_release" ]] || usage

required=(git)
[[ -n "$resolve" ]] || required+=(tar go bun)
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly release_floor=legion-envoy-v30.11.0

if [[ -n "$previous_release" ]]; then
  git -C "$root" rev-parse --verify --quiet origin/main >/dev/null ||
    fail "this repository has no origin/main. Fetch origin/main and its tags, then run this script again."
  base=$(git -C "$root" merge-base HEAD origin/main) || fail "HEAD and origin/main have no merge base."
  mapfile -t tags < <(git -C "$root" tag --list 'legion-envoy-v*' --sort=-v:refname --merged "$base")
  ((${#tags[@]} > 0)) ||
    fail "no legion-envoy-v* tag is an ancestor of the merge base $base of HEAD and origin/main. Fetch the tags, then run this script again."
  commit=${tags[0]}
  note "the previous release is $commit (the newest legion-envoy-v* tag in the history of $base)"
fi

sha=$(git -C "$root" rev-parse --verify --quiet "$commit^{commit}") ||
  fail "$commit is not a commit of this repository."
git -C "$root" merge-base --is-ancestor "$sha" HEAD ||
  fail "$commit ($sha) is not an ancestor of HEAD. Give a commit in the history of HEAD."

floor_sha=$(git -C "$root" rev-parse --verify --quiet "$release_floor^{commit}") ||
  fail "this repository has no tag $release_floor, the oldest release a build of this script may be. Fetch the tags, then run this script again."
git -C "$root" merge-base --is-ancestor "$floor_sha" "$sha" ||
  fail "$commit ($sha) is older than the release $release_floor. The two-build tests need that release or later as the earlier build: it shares one database with this tree's build and writes the default assignee every project now requires (migration 20261111210103), serves on the socket the browser harness holds for it, and signs cookies with that run's shared dev sign-in key."

head_sha=$(git -C "$root" rev-parse HEAD)
mode=archive
if [[ "$sha" != "$head_sha" ]]; then
  note "mode: archive ($commit ($sha) is not HEAD $head_sha)"
else
  reasons=()
  dirty=$(dirty_paths 5)
  if [[ -n "$dirty" ]]; then
    reasons+=("working tree is not clean ($dirty)")
  fi
  if [[ ! -d "$root/node_modules" ]]; then
    reasons+=("$root/node_modules is absent")
  fi
  if ((${#reasons[@]} == 0)); then
    mode=checkout
    note "mode: checkout ($sha matches HEAD, working tree is clean, node_modules is present)"
  else
    reason_text=$(join_by '; ' "${reasons[@]}")
    note "mode: archive ($sha matches HEAD, but $reason_text)"
  fi
fi

if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" ]]; then
  note "$out already holds the build of $sha. It stays as it is."
  exit 0
fi
[[ -z "$(ls -A -- "$out")" ]] ||
  fail "$out is not empty and holds no complete build of $sha. Remove it, or give an empty directory."

if [[ "$mode" == checkout ]]; then
  note "building $commit ($sha) in checkout $root"
  build_parts "$root"
  post_dirty=$(dirty_paths)
  if [[ -n "$post_dirty" ]]; then
    fail "building $sha in checkout $root left changes in the working tree: $post_dirty. This script restores nothing itself: restore each tracked path with git checkout HEAD -- <path>, and remove each untracked (??) one."
  fi
else
  note "building $commit ($sha) in $out/src"
  mkdir -- "$out/src"
  git -C "$root" archive "$sha" | tar -x -C "$out/src" || fail "the archive of $sha did not extract into $out/src."
  readonly src=$out/src

  # The JavaScript parts: the install, the Go contracts the server compiles (regenerated, never the
  # copy in the tree) and the contracts bundle, then the web app and the command. The install, the
  # codegen and the web app are in the order the commit's image build makes them.
  (cd -- "$src" && bun install --frozen-lockfile) || fail "bun install --frozen-lockfile failed in the archive of $sha."
  build_parts "$src"

  # The archive was only where the parts were built, and bun's install fills most of it. Every part
  # above is a copy out of it, so it goes before COMMIT marks the directory complete, and a cache of
  # <dir> carries the parts alone.
  rm -rf -- "$src" || fail "could not remove $src, the archive the parts of $sha were built in."
fi

printf '%s\n' "$sha" >"$out/COMMIT"
note "built $commit ($sha) in $out"
