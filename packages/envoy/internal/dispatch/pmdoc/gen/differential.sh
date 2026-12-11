#!/usr/bin/env bash
# The pmdoc differential: one corpus read at two revisions, each rendering read back by Go and by
# the browser editor's engine, and the head judged against the base (differential_test.go).
#
#   bash differential.sh --base <rev> [--head <rev>] [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
#   CI_COMPARISON_KIND=none bash differential.sh [--head <rev>] [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
#
# --base and --head are git revisions of this repository (a jj commit id is one); --head defaults
# to the working tree. The in-repo corpus (testdata/corpus/*.md and testdata/corpus-display/*.md)
# is always read; each --corpus adds a JSONL file of {"id", "md"} lines, or every *.jsonl in a
# directory, ids prefixed with the file's name. It prints the counts and exits non-zero when
# any GATE count is above zero. With --rendering-reported, churn, engine-tree churn and lost
# fixed points are REPORTED instead of gating. Every flagged document is in <out>/report.jsonl.
#
# Two of its gates are not base-against-head: the cross-reader gates, which hold Go's display read
# (ReadForDisplay) against the browser's engines over the head alone. The display read does not
# exist at every revision, and this script copies only differential_test.go into the base
# revision, so the base has nothing to compare; and the question those two gates answer is not
# whether the head moved but whether Go and the browser read one text the same way, which is what
# the display read is for. The read-only engine reads what DisplayLatest must read
# (engine-readonly.jsonl), and the editing engine what DisplayVersion must.
#
# With the no-base fact CI_COMPARISON_KIND=none
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against) the script archives and builds
# no base revision and dumps the head alone; the comparison (PMDOC_DIFF_NO_BASE=1) runs the gates
# that read the head alone, the head's panics, the engine readings Go's schema refuses and the two
# cross-reader gates, and names each base-against-head gate as having no base, judging nothing
# there. Each refusal of the fact exits 2 before the script reads the corpus or builds anything
# (differential.test.sh).
#
# Needs go, bun and jq, and `bun install` run in the repository.
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
repo=$(git -C "$gen" rev-parse --show-toplevel)
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$repo/.github/scripts/ci-log-guard.sh"
base="" base_given=0 head="" out="" rendering_reported=0 no_base=0
corpora=()
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; base_given=1; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --corpus) corpora+=("$2"); shift 2 ;;
    --out) out=$2; shift 2 ;;
    --rendering-reported) rendering_reported=1; shift ;;
    *) echo "differential.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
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
[ -n "$base" ] || [ "$no_base" = 1 ] || { echo "differential.sh: --base <rev> is required" >&2; exit 2; }
sides=(base head)
if [ "$no_base" = 1 ]; then
  sides=(head)
  echo "differential.sh: no base (CI_COMPARISON_KIND=none): the head alone is dumped and judged" >&2
fi
out=${out:-$(mktemp -d)}
mkdir -p "$out"

corpus=$out/corpus.jsonl
: > "$corpus"
for directory in corpus corpus-display; do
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
# reading and break the base build the first time that reading changes.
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
  (cd "$tree" && GOWORK=off ci_log_guard go test -c -o "$out/$1.test" .)
}
if [ "$no_base" = 0 ]; then build base "$base" drop-judgment; fi
build head "$head"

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
