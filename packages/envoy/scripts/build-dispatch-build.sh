#!/usr/bin/env bash
# Builds one Dispatch build into a directory: the server, its web app, its `dispatch` command, and
# the test data the two-build test (cmd/dispatch/twobuild_*_test.go, `go test -tags twobuild`)
# reads from it. It is the one action of the rule dispatch_build (bazel/dispatch/defs.bzl), which
# packages/envoy/scripts/BUILD.bazel uses for three builds: the previous release and the
# first-rollout release, each from GitHub's archive of the commit its pin file names
# (dispatch-previous-build-commit.txt, dispatch-first-rollout-commit.txt; Bazel fetches the archive
# with the sha256 the same file holds), and this tree, from the files of it the target names; and
# packages/dispatch/e2e/tools/retention-pair.ts runs it outside Bazel on the `git archive` of each
# release its walk builds. The server and its web app take the steps the commit's image build takes
# (packages/envoy/docker/Dockerfile): `bun install --frozen-lockfile --ignore-scripts`, the
# contracts' Go codegen, `bun run build:web` (stamped with the commit, DISPATCH_BUILD=<commit>, so
# one commit builds the same web app wherever it runs), and `go build` of ./cmd/dispatch with
# CGO_ENABLED=0 and `-X main.buildCommit`. The image does not build the `dispatch` command: the
# script builds the contracts bundle, then runs the source's own build-dispatch-cli.sh.
#
#   build-dispatch-build.sh (--archive <tar.gz> | --files <list>) --commit-file <file> --out <dir>
#                           [--go <go>] [--bun <bun>]
#
# --archive is a gzipped tar of a commit, one top directory holding the commit's tree: GitHub's
# archive of it, or `git archive --prefix=<dir>/`'s. --files
# names a file that lists this tree's files the build reads, one path a line, each from the
# directory the script runs in (Bazel's execution root), and each is copied to that path. The first
# line of --commit-file is the commit the build is stamped with, 40 lower-case hex: a pin file's, or
# the stamp of this tree's build. --go and --bun are the go command and the Bun the build runs,
# first on PATH; without them, PATH's. <dir> must be absent or empty.
#
# The output is a function of the inputs: Go builds with GOTOOLCHAIN=local (the go command given,
# never one a go.mod line downloads), -trimpath and -buildvcs=false, and every step runs in a
# directory of its own under TMPDIR, so no path of the machine reaches the build. The Go modules
# and the Bun packages come from the caches GOMODCACHE and BUN_INSTALL_CACHE_DIR name, or from
# the network into a cache of the run's own; the lock files of the source pin them.
#
# Which commit a pin may name - in main's history, and no older than the release
# legion-envoy-v30.11.0 - is held where a pin is written: release-envoy-listener.yaml's
# release_publish, and bazel-shards plan for a dispatch of ci.yaml that names a previous build.
# That release is the oldest either two-build test can run as the earlier side: it carries
# migration 0117, from which two builds share one database, and migration 20261111210103, after
# which a project must name a default assignee, which an older build does not write when it creates
# one (cmd/dispatch/README.md, "Database migrations"); it serves on a socket handed to it
# (DISPATCH_LISTEN_FD), which the browser suite's harness holds for it; and it knows
# DISPATCH_DEV_SIGNIN_SHARED_KEY, the one cookie key that run gives both of its servers
# (packages/dispatch/e2e/run-server.sh).
#
# <dir> then holds:
#   envoy-dispatch                    the server, built with -X main.buildCommit=<commit>
#   web/                              the web app (packages/dispatch/web/dist), DISPATCH_WEB_DIST
#   dispatch.js                       the `dispatch` command bundle, run as `bun dispatch.js`
#   pmdoc/testdata/corpus/            the source's document corpus
#   pmdoc/schema/blocks.json          the source's block manifest (its schema version)
#   text/testdata/                    the source's reference-form fixtures
#   COMMIT                            the commit, written last: a directory with it is complete
set -euo pipefail

usage() {
  printf 'usage: %s (--archive <tar.gz> | --files <list>) --commit-file <file> --out <dir> [--go <go>] [--bun <bun>]\n' "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-build: %s\n' "$*" >&2
}

# absolute <path>: <path> from the directory the script started in, which every argument is
# named from, so a step that changes directory still finds it.
absolute() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s/%s\n' "$PWD" "$1" ;;
  esac
}

archive=
files=
commit_file=
out=
go_command=
bun_command=
while (($# > 0)); do
  case "$1" in
  --archive | --files | --commit-file | --out | --go | --bun)
    (($# >= 2)) && [[ -n $2 ]] || usage
    case $1 in
    --archive) archive=$(absolute "$2") ;;
    --files) files=$(absolute "$2") ;;
    --commit-file) commit_file=$(absolute "$2") ;;
    --out) out=$(absolute "$2") ;;
    --go) go_command=$(absolute "$2") ;;
    --bun) bun_command=$(absolute "$2") ;;
    esac
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n $archive && -z $files || -z $archive && -n $files ]] || usage
[[ -n $commit_file && -n $out ]] || usage

# The go command and Bun given come first on PATH, so every step that runs either, the source's
# own scripts among them, runs them.
for command in "$go_command" "$bun_command"; do
  [[ -z $command ]] && continue
  [[ -x $command ]] || fail "$command is no program this script can run."
  PATH=$(dirname -- "$command"):$PATH
done
export PATH
for command in tar go bun; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it, or name it with --go or --bun, and run this script again."
done

[[ -f $commit_file ]] || fail "$commit_file, the file whose first line is the commit, does not exist."
read -r commit <"$commit_file" || true
[[ $commit =~ ^[0-9a-f]{40}$ ]] ||
  fail "the first line of $commit_file is '$commit', not a commit of 40 lower-case hex."

mkdir -p -- "$out"
[[ -z "$(ls -A -- "$out")" ]] || fail "$out is not empty. Give an empty directory."

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-build.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
src=$work/src
stage=$work/build
mkdir -- "$src" "$stage"

# What the source is, read into $src.
if [[ -n $archive ]]; then
  note "building $commit from $archive"
  tar -xzf "$archive" -C "$src" --strip-components=1 || fail "$archive did not extract into $src."
else
  note "building this tree's files ($files), stamped $commit"
  [[ -f $files ]] || fail "$files, the list of this tree's files, does not exist."
  while IFS= read -r path; do
    [[ -n $path ]] || continue
    case $path in
    /* | ../* | */../* | */.. | ..) fail "$files names $path, which is no path inside this tree." ;;
    esac
    [[ -f $path ]] || fail "$files names $path, which is no file."
    mkdir -p -- "$src/$(dirname -- "$path")"
    cp -- "$path" "$src/$path"
  done <"$files"
fi

# The caches: the ones the environment names, else the run's own under $work, which goes with it.
# Go marks a module cache it writes read-only unless -modcacherw, and the run's own is removed.
# HOME is the run's own, so no configuration of the machine's (a .npmrc, a bunfig.toml, a Go
# environment file) reaches the build.
export HOME=$work/home
export GOMODCACHE=${GOMODCACHE:-$work/gomodcache}
export GOCACHE=${GOCACHE:-$work/gocache}
export BUN_INSTALL_CACHE_DIR=${BUN_INSTALL_CACHE_DIR:-$work/bun-cache}
export GOTOOLCHAIN=local GOFLAGS=-modcacherw GOENV=off CGO_ENABLED=0 DO_NOT_TRACK=1
mkdir -p -- "$HOME"

# The JavaScript parts: the install, the Go contracts the server compiles (regenerated, never the
# copy in the tree) and the contracts bundle, then the web app and the command. The install, the
# codegen and the web app are in the order the commit's image build makes them.
# --ignore-scripts, as the image build of every commit this builds installs (legion-envoy-v30.11.0
# and later): nothing built here needs a dependency's install script. better-sqlite3's fetches its
# prebuilt binary from a GitHub release, else runs node-gyp@latest, which fetches Node's headers,
# all outside the lockfile's integrity; esbuild's checks the platform binary the lockfile already
# installs, and fetches one only when it is missing. The root package.json's postinstall, which
# renders the Dispatch API modules (packages/contracts/src/dispatch-api*.generated.ts), is skipped
# too: @legion/contracts imports them as types alone, which the contracts bundle, the web build
# and the command's bundle erase.
(cd -- "$src" && bun install --frozen-lockfile --ignore-scripts) ||
  fail "bun install --frozen-lockfile --ignore-scripts failed in the source of $commit."
(cd -- "$src/packages/contracts" && bun run gen:go && bun run build) ||
  fail "the contracts build (gen:go, build) of $commit failed."
# The web app is stamped with the commit it builds from (`__DISPATCH_BUILD__` in
# packages/dispatch/web/vite.config.ts, which reads DISPATCH_BUILD before GITHUB_SHA and the
# clock), so a build of one commit has the same bytes wherever it runs, and no build of an earlier
# commit carries the stamp of the run that builds it, which this tree's own dashboard carries too.
(cd -- "$src/packages/dispatch" && DISPATCH_BUILD="$commit" bun run build:web) || fail "the web build (bun run build:web) of $commit failed."
[[ -f "$src/packages/dispatch/web/dist/index.html" ]] || fail "the web build of $commit wrote no web/dist/index.html."
cp -R -- "$src/packages/dispatch/web/dist" "$stage/web"
cli_script=$src/packages/envoy-client/scripts/build-dispatch-cli.sh
[[ -f "$cli_script" ]] ||
  fail "the source of $commit has no packages/envoy-client/scripts/build-dispatch-cli.sh. This script builds the dispatch command only with that script."
(cd -- "$src" && bash "$cli_script" "$stage") || fail "the dispatch command bundle of $commit failed to build."

(cd -- "$src/packages/envoy" &&
  go build -trimpath -buildvcs=false -ldflags "-X main.buildCommit=$commit" -o "$stage/envoy-dispatch" ./cmd/dispatch) ||
  fail "go build ./cmd/dispatch of $commit failed."

readonly dispatch_dir=$src/packages/envoy/internal/dispatch
mkdir -p -- "$stage/pmdoc/testdata" "$stage/pmdoc/schema" "$stage/text"
cp -R -- "$dispatch_dir/pmdoc/testdata/corpus" "$stage/pmdoc/testdata/corpus"
cp -- "$dispatch_dir/pmdoc/schema/blocks.json" "$stage/pmdoc/schema/blocks.json"
cp -R -- "$dispatch_dir/text/testdata" "$stage/text/testdata"

# The parts are built beside the source, so each path from one to the other is the same in every
# run, and only then copied into <dir>, COMMIT last.
cp -R -- "$stage/." "$out/"
printf '%s\n' "$commit" >"$out/COMMIT"
note "built $commit in $out"
