#!/usr/bin/env bash
# Runs the touching-marks probe's writers or readers at the commit a scratch copy holds
# (docs/touching-marks-probe.md). From packages/proof-editor:
#   bash scripts/touching-marks-probe/run.sh writers <copy> <label> [<out> [<set>]]
#   bash scripts/touching-marks-probe/run.sh readers <copy> <out>
# <copy> is a scratch copy of the repository at one commit, and <out> the directory the run's files
# go to, outside the repository.
#
# `writers` writes every tree of one set with Go's Render and with the headless and live browser
# writers, as <out>/go-<label>.json and <out>/js-<label>-<from>.json, 8,000 trees a file. <label>
# names the commit, such as head, prev or main. <set> names the generator gen-<set>.ts: trees (the
# default) for the 24,058 seeded trees, u0085-trees for the 1,050 two-mark trees beside U+0085 and
# U+000B, first-set for the 2,231 trees of the first set. It writes <out>/trees.json with that
# generator first when <out> has none, and prints its sha256, to hold to the doc's. Every label's
# run into one <out> must write the same trees, so it refuses an <out> whose trees.json the
# generator does not write byte for byte. Without <out>, it makes a fresh `mktemp -d` and prints its
# path.
#
# `readers` reads every Markdown of <out>/allmd.json, which collect.ts writes, with pmdoc.Parse and
# the browser engine's parseMarkdown, as <out>/go-read.json and <out>/engine-read.json. It removes
# both first, so that a run that fails leaves neither from an earlier run. The engine reads 50,000
# Markdowns a `bun test`, about 30 s on two CPUs, into <out>/engine-read-<from>.json, which the
# script then joins into engine-read.json and removes.
#
# Each subcommand copies its runners from tests/fixtures/touching-marks-probe/ into the copy, and
# when it ends, whether it passes, fails or is interrupted, removes each file it put there and each
# directory it made. It refuses a path that already exists: that file is another run's, or one a
# killed run left behind, and this run must neither overwrite it nor remove it. Where the copy's
# pmdoc reads and writes through the editor's engine, each subcommand first builds the engine's
# bundle into the copy with packages/envoy/scripts/markdown-engine.sh, which needs cgo (README.md,
# "Development"): no commit holds the bundle, and Go's build of pmdoc embeds it. The bundle stays
# in the copy for the next run. Each `go test` and `bun test` it starts runs under a timeout of
# 175 s, so that none runs past three minutes on a shared machine.
set -u

usage() {
  echo "usage: run.sh writers <copy> <label> [<out> [<set>]]" >&2
  echo "       run.sh readers <copy> <out>" >&2
  echo "<set> is trees (the default), u0085-trees or first-set" >&2
  exit 2
}

probe=$(cd "$(dirname "$0")" && pwd) || exit 1
root=$(cd "$probe/../../../.." && pwd) || exit 1
fixtures=$(cd "$probe/../../tests/fixtures/touching-marks-probe" && pwd) || exit 1
# Where the runners go in the copy: the Go test beside pmdoc's own tests, and the Bun tests three
# directories below the editor package, as in the fixtures directory, so their imports resolve.
go_runner=packages/envoy/internal/dispatch/pmdoc/zz_touching_marks_probe_test.go
bun_runners=tests/touching-marks-probe/runner

copied=()
made=()

# copy_in <file> <absolute path in the copy>
copy_in() {
  local dir=${2%/*} missing=() d
  if [ -e "$2" ]; then
    echo "$2 already exists: another run's, or left by a run that was killed; remove it first" >&2
    return 1
  fi
  while [ -n "$dir" ] && [ ! -e "$dir" ]; do
    missing=("$dir" ${missing[@]+"${missing[@]}"})
    dir=${dir%/*}
  done
  for d in ${missing[@]+"${missing[@]}"}; do
    mkdir -- "$d" || return 1
    made=("$d" ${made[@]+"${made[@]}"})
  done
  copied+=("$2")
  cp -- "$1" "$2"
}

remove_copied() {
  local f d
  for f in ${copied[@]+"${copied[@]}"}; do
    rm -f -- "$f"
  done
  for d in ${made[@]+"${made[@]}"}; do
    rmdir -- "$d"
  done
}

trap remove_copied EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# outside <directory>: prints the directory's absolute path, or exits where it is inside the
# repository, whose working copy would take in the run's files.
outside() {
  local dir
  dir=$(cd "$1" && pwd) || exit 1
  case "$dir/" in
    "$root"/*)
      echo "<out> must be outside the repository at $root" >&2
      exit 2
      ;;
  esac
  echo "$dir"
}

writers() {
  if [ "$#" -lt 2 ] || [ "$#" -gt 4 ]; then usage; fi
  local copy label=$2 out=${3:-} set=${4:-trees} fresh total from
  case "$set" in
    trees | u0085-trees | first-set) ;;
    *) usage ;;
  esac
  copy=$(cd "$1" && pwd) || exit 1
  if [ -z "$out" ]; then
    out=$(mktemp -d) || exit 1
  fi
  out=$(outside "$out") || exit $?
  echo "writing to $out"

  if [ ! -e "$out/trees.json" ]; then
    bun "$probe/gen-$set.ts" "$out/trees.json" || exit 1
  else
    fresh=$(mktemp) || exit 1
    if ! bun "$probe/gen-$set.ts" "$fresh" >/dev/null; then
      rm -f -- "$fresh"
      exit 1
    fi
    if ! cmp -s -- "$fresh" "$out/trees.json"; then
      rm -f -- "$fresh"
      echo "$out/trees.json holds other trees than gen-$set.ts writes: give each set an <out> of its own" >&2
      exit 2
    fi
    rm -f -- "$fresh"
  fi
  sha256sum "$out/trees.json"

  "$root/packages/envoy/scripts/markdown-engine.sh" "$copy" || exit 1

  copy_in "$fixtures/touching_marks_probe_test.go.txt" "$copy/$go_runner" || exit 1
  copy_in "$fixtures/writers.probe.ts" "$copy/packages/proof-editor/$bun_runners/writers.test.ts" ||
    exit 1

  (cd "$copy/packages/envoy" &&
    PROBE_TREES="$out/trees.json" PROBE_OUT="$out/go-$label.json" GOWORK=off \
      timeout 175 go test -count=1 -run '^TestTouchingMarksProbeRender$' ./internal/dispatch/pmdoc/) ||
    exit 1

  total=$(PROBE_TREES="$out/trees.json" bun -e \
    'console.log(JSON.parse(require("node:fs").readFileSync(process.env.PROBE_TREES, "utf8")).length)') ||
    exit 1
  for ((from = 0; from < total; from += 8000)); do
    (cd "$copy/packages/proof-editor" &&
      PROBE_TREES="$out/trees.json" PROBE_OUT="$out/js-$label-$from.json" \
        PROBE_FROM="$from" PROBE_TO="$((from + 8000))" \
        timeout 175 bun test "$bun_runners/writers.test.ts") || exit 1
  done
}

readers() {
  if [ "$#" -ne 2 ]; then usage; fi
  local copy out total from parts=()
  copy=$(cd "$1" && pwd) || exit 1
  out=$(outside "$2") || exit $?
  if [ ! -f "$out/allmd.json" ]; then
    echo "$out/allmd.json is missing: run collect.ts first" >&2
    exit 2
  fi
  rm -f -- "$out/go-read.json" "$out/engine-read.json"

  "$root/packages/envoy/scripts/markdown-engine.sh" "$copy" || exit 1

  copy_in "$fixtures/touching_marks_probe_test.go.txt" "$copy/$go_runner" || exit 1
  copy_in "$fixtures/reader.probe.ts" "$copy/packages/proof-editor/$bun_runners/reader.test.ts" ||
    exit 1

  (cd "$copy/packages/envoy" &&
    PROBE_IN="$out/allmd.json" PROBE_OUT="$out/go-read.json" GOWORK=off \
      timeout 175 go test -count=1 -run '^TestTouchingMarksProbeParse$' ./internal/dispatch/pmdoc/) ||
    exit 1

  total=$(PROBE_IN="$out/allmd.json" bun -e \
    'console.log(JSON.parse(require("node:fs").readFileSync(process.env.PROBE_IN, "utf8")).length)') ||
    exit 1
  for ((from = 0; from < total; from += 50000)); do
    parts+=("$out/engine-read-$from.json")
    (cd "$copy/packages/proof-editor" &&
      PROBE_IN="$out/allmd.json" PROBE_OUT="$out/engine-read-$from.json" \
        PROBE_FROM="$from" PROBE_TO="$((from + 50000))" \
        timeout 175 bun test "$bun_runners/reader.test.ts") || exit 1
  done
  # Each part is a JSON array; their elements joined in order are the one array a single read
  # writes.
  bun -e '
    const { readFileSync, writeFileSync } = require("node:fs");
    const [, target, ...parts] = process.argv;
    const bodies = parts.map((part) => readFileSync(part, "utf8").slice(1, -1)).filter((b) => b !== "");
    writeFileSync(target, "[" + bodies.join(",") + "]");
  ' "$out/engine-read.json" ${parts[@]+"${parts[@]}"} || exit 1
  rm -f -- ${parts[@]+"${parts[@]}"}
}

case "${1:-}" in
  writers)
    shift
    writers "$@"
    ;;
  readers)
    shift
    readers "$@"
    ;;
  *) usage ;;
esac
