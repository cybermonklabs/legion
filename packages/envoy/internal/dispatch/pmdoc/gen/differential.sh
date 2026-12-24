#!/usr/bin/env bash
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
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
repo=$(git -C "$gen" rev-parse --show-toplevel)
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

build() {
  local tree=$pmdoc
  if [ -n "$2" ]; then
    local root=$out/$1-tree
    rm -rf "$root" && mkdir -p "$root"
    git -C "$repo" archive "$2" packages/envoy | tar -x -C "$root"
    tree=$root/packages/envoy/internal/dispatch/pmdoc
    cp "$pmdoc/differential_test.go" "$tree/"
    if [ "${3:-}" = drop-judgment ]; then rm -f "$tree/differential_gate_test.go"; fi
  fi
  (cd "$tree" && GOWORK=off go test -tags testhooks -c -o "$out/$1.test" .)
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
