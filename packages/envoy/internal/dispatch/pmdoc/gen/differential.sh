#!/usr/bin/env bash
# The pmdoc differential: one corpus read at two revisions, each rendering read back by Go and by
# the browser editor's engine, and the head judged against the base (differential_test.go).
#
#   bash differential.sh --base <rev> [--head <rev>] [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
#   CI_COMPARISON_KIND=none bash differential.sh [--head <rev>] [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
#   bash differential.sh --base-build <dir> --head-test <binary> [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
#
# --base and --head are git revisions of this repository (a jj commit id is one); --head defaults
# to the working tree. The in-repo corpus (testdata/corpus/*.md, testdata/corpus-display/*.md and
# testdata/diffcorpus/*.md, inputs the differential alone reads) is always read; each --corpus adds
# a JSONL file of {"id", "md"} lines, or every *.jsonl in a directory, ids prefixed with the file's
# name. It prints the counts and exits non-zero when
# any GATE count is above zero. With --rendering-reported, churn, engine-tree churn and lost
# fixed points are REPORTED instead of gating. Every flagged document is in <out>/report.jsonl.
#
# The third form is //packages/envoy/internal/dispatch/pmdoc/gen:differential's, which reads no git
# and builds nothing: Bazel built pmdoc's test binary at each side (differential.bzl). --head-test
# is the head's. --base-build is the base's build directory: its `state` is the change base's
# (bazel/change_base.bzl), and under base its `pmdoc.test` is the base's binary; under none the run
# has the no-base fact, as CI_COMPARISON_KIND=none gives it; under unset, which names no base, the
# script exits 2.
#
# Two of its gates are not base-against-head: the cross-reader gates, which hold Go's display read
# (ReadForDisplay) against the browser's engines over the head alone. The display read does not
# exist at every revision, and this script copies only differential_test.go into the base
# revision, so the base has nothing to compare; and the question those two gates answer is not
# whether the head moved but whether Go and the browser read one text the same way, which is what
# the display read is for. The read-only engine reads what DisplayLatest must read
# (engine-readonly.jsonl), and the editing engine what DisplayVersion must.
#
# With the no-base fact CI_COMPARISON_KIND=none the script archives and builds
# no base revision and dumps the head alone; the comparison (PMDOC_DIFF_NO_BASE=1) runs the gates
# that read the head alone, the head's panics, the engine readings Go's schema refuses and the two
# cross-reader gates, and names each base-against-head gate as having no base, judging nothing
# there. Each refusal of the fact, and of a third form that cannot run, exits 2 before the script
# reads the corpus or builds anything (differential.test.sh).
#
# The first two forms need go, bun and jq, and `bun install` run in the repository; the third,
# bun, jq and that install.
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
base="" base_given=0 head="" out="" rendering_reported=0 no_base=0
base_build="" base_build_given=0 head_test="" head_test_given=0 built=0
corpora=()
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; base_given=1; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --base-build) base_build=$2; base_build_given=1; shift 2 ;;
    --head-test) head_test=$2; head_test_given=1; shift 2 ;;
    --corpus) corpora+=("$2"); shift 2 ;;
    --out) out=$2; shift 2 ;;
    --rendering-reported) rendering_reported=1; shift ;;
    *) echo "differential.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
if [ "$base_build_given" = 1 ] || [ "$head_test_given" = 1 ]; then
  if [ "$base_build_given" != 1 ] || [ "$head_test_given" != 1 ]; then
    echo "differential.sh: --base-build and --head-test go together: Bazel's build of each side" >&2
    exit 2
  fi
  if [ "$base_given" = 1 ] || [ -n "$head" ] || [ -n "${CI_COMPARISON_KIND+set}" ]; then
    echo "differential.sh: --base-build names the base and --head-test the head, so it takes no --base, --head or CI_COMPARISON_KIND" >&2
    exit 2
  fi
  [ -f "$base_build/state" ] && [ -r "$base_build/state" ] ||
    { echo "differential.sh: --base-build names $base_build, which holds no readable state" >&2; exit 2; }
  state=$(cat "$base_build/state")
  case $state in
    base)
      [ -s "$base_build/pmdoc.test" ] && [ -x "$base_build/pmdoc.test" ] ||
        { echo "differential.sh: the change base's state is base, and $base_build holds no built pmdoc.test" >&2; exit 2; }
      ;;
    none) no_base=1 ;;
    unset)
      echo "differential.sh: the change base's state is unset: Bazel's client environment held no LEGION_BASE_SHA and no CI_COMPARISON_KIND=none (bazel/change_base.bzl); CI's legs export one (.github/scripts/ci-leg.sh), and a run outside CI names its base with LEGION_BASE_SHA=<commit> bazel test <target>" >&2
      exit 2
      ;;
    *)
      echo "differential.sh: $base_build/state holds '$state', and a change base's state is base, none or unset" >&2
      exit 2
      ;;
  esac
  [ -s "$head_test" ] && [ -x "$head_test" ] ||
    { echo "differential.sh: --head-test names $head_test, which is no built test binary" >&2; exit 2; }
  built=1
fi
if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ]; then
    echo "differential.sh: CI_COMPARISON_KIND is '$CI_COMPARISON_KIND': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" >&2
    exit 2
  fi
  if [ "$base_given" = 1 ]; then
    echo "differential.sh: --base '$base' names a base, and CI_COMPARISON_KIND=none says this run has none" >&2
    exit 2
  fi
  no_base=1
fi
[ -n "$base" ] || [ "$no_base" = 1 ] || [ "$built" = 1 ] || { echo "differential.sh: --base <rev> is required" >&2; exit 2; }
# git names a revision of the repository, which the third form does not read.
if [ "$built" = 0 ]; then
  repo=$(git -C "$gen" rev-parse --show-toplevel)
fi
sides=(base head)
if [ "$no_base" = 1 ]; then
  sides=(head)
  echo "differential.sh: no base (CI_COMPARISON_KIND=none): the head alone is dumped and judged" >&2
fi
out=${out:-$(mktemp -d)}
mkdir -p "$out"

corpus=$out/corpus.jsonl
: > "$corpus"
for directory in corpus corpus-display diffcorpus; do
  for file in "$pmdoc/testdata/$directory"/*.md; do
    jq -Rsc --arg id "$directory:$(basename "$file" .md)" '{id: $id, md: .}' "$file" >> "$corpus"
  done
done
for path in "${corpora[@]}"; do
  if [ -d "$path" ]; then files=("$path"/*.jsonl); else files=("$path"); fi
  for file in "${files[@]}"; do
    jq -c --arg file "$(basename "$file" .jsonl)" '{id: ($file + ":" + (.id | tostring)), md: .md}' "$file" >> "$corpus"
  done
done
echo "corpus: $(wc -l < "$corpus") documents in $out" >&2

# One test binary per revision. The head is built whole, from the working tree or from the
# revision --head names, since it is the binary that judges. The base is built with its own
# revision of everything but the reading, which is the head's copy (differential_test.go), and
# with no judgment at all: it runs the dump alone, and a judgment of its own
# (differential_gate_test.go, once a base carries this commit) would compile against the head's
# reading and break the base build the first time that reading changes. The third form's binaries
# are built so by Bazel (differential.bzl), and copied here.
build() { # <name> <rev or empty for the working tree> <"drop-judgment" to build it without one>
  local tree=$pmdoc
  if [ -n "$2" ]; then
    local root=$out/$1-tree
    rm -rf "$root" && mkdir -p "$root"
    git -C "$repo" archive "$2" packages/envoy | tar -x -C "$root"
    tree=$root/packages/envoy/internal/dispatch/pmdoc
    cp "$pmdoc/differential_test.go" "$tree/"
    if [ "${3:-}" = drop-judgment ]; then rm -f "$tree/differential_gate_test.go"; fi
  fi
  (cd "$tree" && GOWORK=off go test -c -o "$out/$1.test" .)
}
if [ "$built" = 1 ]; then
  if [ "$no_base" = 0 ]; then cp "$base_build/pmdoc.test" "$out/base.test"; fi
  cp "$head_test" "$out/head.test"
else
  if [ "$no_base" = 0 ]; then build base "$base" drop-judgment; fi
  build head "$head"
fi

waitAll() {
  local failed=0
  for pid in "$@"; do wait "$pid" || failed=1; done
  return "$failed"
}

shards=${PMDOC_DIFF_SHARDS:-$(( $(nproc) / 4 > 0 ? $(nproc) / 4 : 1 ))}
engineRead() {
  local in=$1 result=$2
  shift 2
  split -n "l/$shards" -d -a 3 "$in" "$result.in."
  local pids=()
  for part in "$result".in.*; do
    bun "$gen/differential.ts" "$part" "${part/.in./.out.}" "$@" 2>> "$result.log" &
    pids+=($!)
  done
  waitAll "${pids[@]}" || { tail -n 20 "$result.log" >&2; return 1; }
  cat "$result".out.* > "$result"
  rm -f "$result".in.* "$result".out.*
}

engineRead "$corpus" "$out/engine.jsonl" md
# The third pass: the same corpus through the read-only engine, which is what a reader is shown
# and what the head's display read is held to (the cross-reader gate, above).
engineRead "$corpus" "$out/engine-readonly.jsonl" md --read-only
pids=() logs=()
for side in "${sides[@]}"; do
  PMDOC_DIFF_CORPUS=$corpus PMDOC_DIFF_ENGINE=$out/engine.jsonl PMDOC_DIFF_OUT=$out/$side.jsonl \
    "$out/$side.test" -test.run '^TestDifferentialDump$' -test.count=1 -test.timeout=0 > "$out/$side.log" 2>&1 &
  pids+=($!)
  logs+=("$out/$side.log")
done
waitAll "${pids[@]}" || { tail -n 20 "${logs[@]}" >&2; exit 1; }
pids=()
for side in "${sides[@]}"; do
  engineRead "$out/$side.jsonl" "$out/$side-engine.jsonl" render engine_render &
  pids+=($!)
done
waitAll "${pids[@]}"
# The comparison is the whole point of the run, and a head binary that holds no judgment runs no
# test here and still exits 0 (`testing: warning: no tests to run`), so the driver reads its
# output: no gate line is a failure, whatever the test binary's status.
compare=0
if [ "$no_base" = 1 ]; then
  comparison=(-u PMDOC_DIFF_BASE -u PMDOC_DIFF_BASE_ENGINE PMDOC_DIFF_NO_BASE=1)
else
  comparison=(-u PMDOC_DIFF_NO_BASE PMDOC_DIFF_BASE="$out/base.jsonl" PMDOC_DIFF_BASE_ENGINE="$out/base-engine.jsonl")
fi
env "${comparison[@]}" PMDOC_DIFF_CORPUS="$corpus" PMDOC_DIFF_ENGINE="$out/engine.jsonl" PMDOC_DIFF_HEAD="$out/head.jsonl" \
  PMDOC_DIFF_HEAD_ENGINE="$out/head-engine.jsonl" \
  PMDOC_DIFF_ENGINE_READONLY="$out/engine-readonly.jsonl" \
  PMDOC_DIFF_RENDERING_REPORTED="$rendering_reported" \
  PMDOC_DIFF_REPORT="$out/report.jsonl" \
  "$out/head.test" -test.run '^TestDifferentialCompare$' -test.count=1 -test.timeout=0 \
  2>&1 | tee "$out/compare.log" || compare=$?
if ! grep -q '^GATE ' "$out/compare.log"; then
  echo "differential.sh: the comparison judged nothing (no GATE line in $out/compare.log): the head binary holds no TestDifferentialCompare" >&2
  exit 1
fi
exit "$compare"
