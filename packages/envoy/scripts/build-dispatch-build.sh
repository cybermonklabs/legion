#!/usr/bin/env bash
# Builds one Dispatch build from a commit of this repository into a directory: the server, its web
# app, its `dispatch` command, and the test data the two-build test (cmd/dispatch/twobuild_*_test.go,
# `go test -tags twobuild`) reads from it. It builds from `git archive` of the commit, so it makes
# no worktree, branch or checkout. The server and its web app take the steps the commit's image
# build takes (packages/envoy/docker/Dockerfile): `bun install --frozen-lockfile --ignore-scripts`, the contracts'
# Go codegen, `bun run build:web` (stamped with the commit, DISPATCH_BUILD=<sha>, so one commit
# builds the same web app wherever it runs), and `go build` of ./cmd/dispatch with
# `-X main.buildCommit`.
# The image does not build the `dispatch` command: the script builds the contracts bundle, then
# runs the commit's own build-dispatch-cli.sh. `go build` runs with `GOTOOLCHAIN=auto`, so a
# commit that needs another Go toolchain gets it.
#
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --out <dir> [--receipt <file>]
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --web-only [--repo <git-dir>] --out <dir> [--receipt <file>]
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --out <dir> [--receipt <file>]
#   packages/envoy/scripts/build-dispatch-build.sh --commit <sha|tag> --resolve
#   packages/envoy/scripts/build-dispatch-build.sh --previous-release --resolve
#
# --web-only builds only the web app (web/) and COMMIT, without go, the server binary, the CLI
# bundle, or the server floor-release check. --repo <git-dir> requires --web-only and reads
# --commit from that repository instead of this checkout, bypassing the ancestor-of-HEAD check.
# A shallow scratch repository must fetch the requested commit before this script runs.
# --previous-release builds the newest legion-envoy-v* tag that is an ancestor of
# `git merge-base HEAD origin/main`: the release production ran before this branch. --commit HEAD
# builds the current branch the same way. Put <dir> under $TMPDIR. <dir> must be absent or empty,
# or hold a complete build of the same commit in the requested mode, which the script leaves as it
# is. A full build can supply --web-only, but web-only output cannot supply a full build. --resolve
# builds nothing: it makes the same full-build refusals and prints the full sha it would build,
# so a caller can key a cache of <dir> by it before the build (dispatch-build-prepare.sh resolve,
# which the `builds` steps of ci.yaml and of ci-caches.yaml's dispatch-builds fill run).
#
# It builds in <dir>/src, the commit's archive, and removes that directory once it has copied the
# parts out of it, so a cache of <dir> holds the build alone. <dir> then holds:
#   envoy-dispatch                    the server, built with -X main.buildCommit=<sha>
#   web/                              the web app (packages/dispatch/web/dist), DISPATCH_WEB_DIST
#   dispatch.js                       the `dispatch` command bundle, run as `bun dispatch.js`
#   pmdoc/testdata/corpus/            the commit's document corpus
#   pmdoc/schema/blocks.json          the commit's block manifest (its schema version)
#   text/testdata/                    the commit's reference-form fixtures
#   COMMIT                            the full sha, written last for the requested build mode
#
# Its last lines, the receipt, say that <dir> holds the build. The first says that it built it, or
# that <dir> already held it. Each after it is sha256sum's line, `<sha-256 in hex>  <path from
# <dir>>`, for one part a later test reads, in this order: envoy-dispatch, dispatch.js,
# web/index.html, and the entry chunk web/assets/<name>.js, the one
# `<script type="module" crossorigin src="/assets/<name>.js"></script>` web/index.html names. So a
# caller that reads only the receipt can compare those parts with another digest of them. A
# --web-only request lists only web/index.html and the entry chunk, also when <dir> holds a full
# build. A web/index.html that names no entry chunk, or more than one, fails the run without a
# receipt. --receipt <file> first copies every immediate regular web/assets/*.js file, including
# empty files, into a new <file>.scripts/ directory under the same base names. Nested scripts and
# non-.js assets are excluded. A .js symlink or other non-regular member, or an entry outside that
# immediate population, fails without a receipt. An existing snapshot or a failed copy also fails.
# It then writes these receipt lines, each with its newline, to exactly <file> before printing
# them, and fails if it cannot write them. It creates no parent directory. Without --receipt it
# writes neither a receipt file nor a snapshot. --resolve rejects --receipt.
#
# Full builds refuse a commit that is not an ancestor of HEAD, and a commit older than the release
# legion-envoy-v30.11.0, the oldest build either two-build test can run as the earlier side. That
# release carries migration 0117, from which two builds share one database, and migration
# 20261111210103, after which a project must name a default assignee, which an older build does not
# write when it creates one (cmd/dispatch/README.md, "Database migrations"); it serves on a socket handed to it (DISPATCH_LISTEN_FD), which the
# browser suite's harness holds for it; and it knows DISPATCH_DEV_SIGNIN_SHARED_KEY, the one cookie
# key that run gives both of its servers (packages/dispatch/e2e/run-server.sh). A full build and
# --previous-release also refuse a shallow clone, whose cut hides the release history from git,
# naming the fetch that makes it whole.
set -euo pipefail

usage() {
  printf 'usage: %s (--commit <sha|tag> | --previous-release) (--out <dir> [--receipt <file>] | --resolve)\n       %s --commit <sha|tag> --web-only [--repo <git-dir>] --out <dir> [--receipt <file>]\n' "$0" "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
}

# entry_chunk sets entry to the path from <dir> of the web app's entry chunk, found with the pattern
# entryChunkIn (packages/dispatch/e2e/harness-processes.ts) reads the same page with. It counts the
# matches, where entryChunkIn takes the first, so a page that names two fails here.
entry_chunk() {
  local -r page=$out/web/index.html
  local -r pattern='<script type="module" crossorigin src="(/assets/[^"]+\.js)"></script>'
  local html chunks=()
  html=$(<"$page")
  while [[ "$html" =~ $pattern ]]; do
    chunks+=("${BASH_REMATCH[1]}")
    html=${html#*"${BASH_REMATCH[0]}"}
  done
  ((${#chunks[@]} > 0)) ||
    fail "$page names no entry chunk, no <script type=\"module\" crossorigin src=\"/assets/<name>.js\"></script>."
  ((${#chunks[@]} == 1)) || fail "$page names ${#chunks[@]} entry chunks (${chunks[*]}), not one."
  entry=web${chunks[0]}
  [[ -f "$out/$entry" ]] || fail "$page names the entry chunk ${chunks[0]}, which is not a file of $out/web."
}

# Write the receipt before printing it, so a failed write prints no success receipt.
receipt() {
  local parts=() digests lines entry script
  [[ -n "$web_only" ]] || parts=(envoy-dispatch dispatch.js)
  entry_chunk
  parts+=(web/index.html "$entry")
  digests=$(cd -- "$out" && sha256sum -- "${parts[@]}") || fail "sha256sum could not read the parts of the build in $out."
  printf -v lines 'build-dispatch-build: %s\n%s\n' "$1" "$digests"
  if [[ -n "$receipt" ]]; then
    (
      shopt -s nullglob dotglob
      [[ "${entry#web/assets/}" != */* ]] ||
        fail "$out/web/index.html names $entry, which is not an immediate file of $out/web/assets."
      mkdir -- "$receipt.scripts" || fail "could not create the JavaScript snapshot $receipt.scripts."
      for script in "$out/web/assets/"*.js; do
        [[ -f "$script" && ! -L "$script" ]] || fail "$script is not a regular JavaScript file."
        cp -- "$script" "$receipt.scripts/${script##*/}" ||
          fail "could not copy $script into the JavaScript snapshot $receipt.scripts."
      done
    ) || fail "could not write the receipt to $receipt."
    printf '%s' "$lines" >"$receipt" || fail "could not write the receipt to $receipt."
  fi
  printf '%s' "$lines" >&2
}

commit=
previous_release=
resolve=
web_only=
repo=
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
[[ -z "$resolve" || -z "$web_only" ]] || usage
[[ -z "$resolve" || -z "$receipt" ]] || usage
[[ -z "$repo" || -n "$web_only" ]] || usage

required=(git)
if [[ -z "$resolve" ]]; then
  required+=(tar bun sha256sum)
  [[ -n "$web_only" ]] || required+=(go)
fi
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly release_floor=legion-envoy-v30.11.0
source_repo=${repo:-$root}
readonly source_repo

# A shallow clone's history ends at a cut, and git reads a commit beneath the cut as an ancestor
# of nothing, so neither the previous release nor whether a commit descends from the floor release
# can be read from it. A full build and --previous-release refuse it, as edited-migrations-base.sh
# does, rather than fetch; a --web-only build of --commit reads neither.
if [[ -z "$web_only" || -n "$previous_release" ]]; then
  shallow=$(git -C "$root" rev-parse --is-shallow-repository) ||
    fail "git could not read whether this repository is shallow, so whether its history holds the release $release_floor is unknown."
  if [[ "$shallow" != false ]]; then
    fail "this repository is shallow (git rev-parse --is-shallow-repository printed '$shallow'), so its history ends at a cut and git reads a commit beneath it as an ancestor of nothing: neither the previous release nor whether a commit descends from the release $release_floor can be read from it. Fetch the whole history beneath the cut, main and the release tags, without their files, as .github/scripts/fetch-main-history.sh does (it also names HEAD, which origin lacks until HEAD is pushed, and which --unshallow deepens anyway): git fetch --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'. Then run this script again."
  fi
fi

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

sha=$(git -C "$source_repo" rev-parse --verify --quiet "$commit^{commit}") ||
  fail "$commit is not a commit of $source_repo."
if [[ -z "$repo" ]]; then
  git -C "$root" merge-base --is-ancestor "$sha" HEAD ||
    fail "$commit ($sha) is not an ancestor of HEAD. Give a commit in the history of HEAD."
fi

if [[ -z "$web_only" ]]; then
  floor_sha=$(git -C "$root" rev-parse --verify --quiet "$release_floor^{commit}") ||
    fail "this repository has no tag $release_floor, the oldest release a build of this script may be. Fetch the tags, then run this script again."
  git -C "$root" merge-base --is-ancestor "$floor_sha" "$sha" ||
    fail "$commit ($sha) is older than the release $release_floor. The two-build tests need that release or later as the earlier build: it shares one database with this tree's build and writes the default assignee every project now requires (migration 20261111210103), serves on the socket the browser harness holds for it, and signs cookies with that run's shared dev sign-in key."
fi

if [[ -n "$resolve" ]]; then
  printf '%s\n' "$sha"
  exit 0
fi

mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
readonly out
if [[ -f "$out/COMMIT" && "$(<"$out/COMMIT")" == "$sha" &&
  -f "$out/web/index.html" && -d "$out/web/assets" ]] &&
  { [[ -n "$web_only" ]] ||
    [[ -x "$out/envoy-dispatch" && -f "$out/dispatch.js" &&
      -d "$out/pmdoc/testdata/corpus" && -f "$out/pmdoc/schema/blocks.json" &&
      -d "$out/text/testdata" ]]; }; then
  receipt "$out already holds the build of $sha. It stays as it is."
  exit 0
fi
[[ -z "$(ls -A -- "$out")" ]] ||
  fail "$out is not empty and holds no complete build of $sha. Remove it, or give an empty directory."

note "building $commit ($sha) in $out/src"
mkdir -- "$out/src"
git -C "$source_repo" archive "$sha" | tar -x -C "$out/src" || fail "the archive of $sha did not extract into $out/src."
readonly src=$out/src

# The JavaScript parts: the install, the Go contracts the server compiles (regenerated, never the
# copy in the tree) and the contracts bundle, then the web app and the command. The install, the
# codegen and the web app are in the order the commit's image build makes them.
(cd -- "$src" && bun install --frozen-lockfile --ignore-scripts) || fail "bun install --frozen-lockfile --ignore-scripts failed in the archive of $sha."
(cd -- "$src/packages/contracts" && bun run gen:go && bun run build) ||
  fail "the contracts build (gen:go, build) of $sha failed."
# The web app is stamped with the commit it builds from (`__DISPATCH_BUILD__` in
# packages/dispatch/web/vite.config.ts, which reads DISPATCH_BUILD before GITHUB_SHA and the
# clock), so a build of one commit has the same bytes wherever it runs, and no build of an earlier
# commit carries the stamp of the run that builds it, which this tree's own dashboard carries too.
(cd -- "$src/packages/dispatch" && DISPATCH_BUILD="$sha" bun run build:web) || fail "the web build (bun run build:web) of $sha failed."
[[ -f "$src/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $sha wrote no web/dist/index.html."
cp -R -- "$src/packages/dispatch/web/dist" "$out/web"
if [[ -z "$web_only" ]]; then
  cli_script=$src/packages/envoy-client/scripts/build-dispatch-cli.sh
  [[ -f "$cli_script" ]] ||
    fail "$sha has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
  bash "$cli_script" "$out" || fail "the dispatch command bundle of $sha failed to build."

  (cd -- "$src/packages/envoy" &&
    GOTOOLCHAIN=auto go build -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch) ||
    fail "go build ./cmd/dispatch of $sha failed."

  readonly dispatch_dir=$src/packages/envoy/internal/dispatch
  mkdir -p -- "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
  cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"
  cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$out/pmdoc/schema/blocks.json"
  cp -R -- "$dispatch_dir/text/testdata" "$out/text/testdata"
fi

# The archive was only where the parts were built, and bun's install fills most of it. Every part
# above is a copy out of it, so it goes before COMMIT marks the directory complete, and a cache of
# <dir> carries the parts alone.
rm -rf -- "$src" || fail "could not remove $src, the archive the parts of $sha were built in."

printf '%s\n' "$sha" >"$out/COMMIT"
receipt "built $commit ($sha) in $out"
