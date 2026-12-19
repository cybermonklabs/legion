#!/usr/bin/env bash
# Builds the builds of one supersede fixture, the selected pair of a superseded migration L and the
# migration N that supersedes it, for a fixture run of the two-build suite (README.md, "A fixture
# run of the two-build suite"): the base's migration-only
# program, the candidate's, the base's server holding L and not N (the L-only release) and, for the
# synthetic pair, the base's server holding neither, each in a directory of its own bound to its
# source and fixture by its record (internal/pgmigrate/cmd/supersede-fixture, "build").
#
#   packages/envoy/scripts/build-dispatch-supersede-fixture.sh --base <commit> [--supersedes-version <N>] --assets <dir> --out <dir>
#
# It runs four steps, in this checkout, the candidate:
#   1. go build of the supersede-fixture command into <out>/supersede-fixture;
#   2. supersede-fixture select into <out>/manifest.json, which refuses invalid selections before
#      building old or application bundles: no --supersedes-version selects the synthetic pair,
#      a given one that real N alone;
#   3. build-dispatch-build.sh --commit <base> --out <assets>, the base's ordinary build, unchanged,
#      which leaves a complete build of that commit as it is, such as one a cache restored;
#   4. supersede-fixture build --assets <assets> into <out>/<variant> for each variant of the pair:
#      old-driver, head-driver, landed and, for the synthetic pair, plain. A variant's directory
#      that holds that variant's complete build, such as one a cache restored, stays as it is.
# <out> holds no manifest.json yet; put <out> and <assets> under $TMPDIR or the runner's temp. The
# ordinary build's directory is never a fixture build: it holds no SUPERSEDE_FIXTURE.json, and the
# server variants are directories of their own that copy its web app, dispatch.js, pmdoc and text
# beside their own server. So this script changes neither build-dispatch-build.sh nor the cache
# keys hashed from it.
#
# It stages nothing into this checkout. Before the Go test binary and the browser server compile,
# a synthetic run stages the head's files into the checkout it runs in:
#   <out>/supersede-fixture stage --manifest <out>/manifest.json --variant head \
#     --into packages/envoy/internal/dispatch/store/migrations
set -euo pipefail

usage() {
  printf 'usage: %s --base <commit> [--supersedes-version <N>] --assets <dir> --out <dir>\n' "$0" >&2
  exit 2
}

fail() {
  printf 'build-dispatch-supersede-fixture: %s\n' "$*" >&2
  exit 1
}

note() {
  printf 'build-dispatch-supersede-fixture: %s\n' "$*" >&2
}

base=
assets=
out=
selection=()
while (($# > 0)); do
  case "$1" in
  --base)
    (($# >= 2)) || usage
    base=$2
    shift 2
    ;;
  --supersedes-version)
    (($# >= 2)) || usage
    # Passed as given, an empty value too, which select refuses: only an omitted flag selects the
    # synthetic pair.
    selection=(--supersedes-version "$2")
    shift 2
    ;;
  --assets)
    (($# >= 2)) || usage
    assets=$2
    shift 2
    ;;
  --out)
    (($# >= 2)) || usage
    out=$2
    shift 2
    ;;
  *) usage ;;
  esac
done
[[ -n "$base" && -n "$assets" && -n "$out" ]] || usage

for command in git go; do
  command -v "$command" >/dev/null || fail "the command $command is necessary. Install it and run this script again."
done

envoy=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
readonly envoy
mkdir -p -- "$out" "$assets"
out=$(cd -- "$out" && pwd -P)
assets=$(cd -- "$assets" && pwd -P)
readonly out assets
[[ ! -e "$out/manifest.json" ]] || fail "$out already holds a manifest.json. Give a directory with none."

started=$SECONDS
(cd -- "$envoy" && go build -o "$out/supersede-fixture" ./internal/pgmigrate/cmd/supersede-fixture) ||
  fail "go build of the supersede-fixture command failed."
note "built the supersede-fixture command in $((SECONDS - started))s"

(cd -- "$envoy" && "$out/supersede-fixture" select --base "$base" "${selection[@]}" --out "$out/manifest.json" >/dev/null) ||
  fail "the selection of $base ${selection[*]} was refused, before building old or application bundles. Its reason is above."

sha=$(git -C "$envoy" rev-parse --verify --quiet "$base^{commit}") || fail "$base is not a commit of this repository."
started=$SECONDS
bash "$envoy/scripts/build-dispatch-build.sh" --commit "$sha" --out "$assets" ||
  fail "the ordinary build of the base $sha failed."
note "the base's ordinary build is in $assets ($((SECONDS - started))s)"

started=$SECONDS
(cd -- "$envoy" && "$out/supersede-fixture" build --manifest "$out/manifest.json" --assets "$assets" --out "$out" >/dev/null) ||
  fail "a build of the fixture failed. Its reason is above."
note "built the fixture's variants into $out ($((SECONDS - started))s); the manifest is $out/manifest.json"
