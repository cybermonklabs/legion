#!/usr/bin/env bash
# The pmdoc differential: one corpus read at two revisions, each rendering read back by Go and by
# the browser editor's engine, and the head judged against the base (differential_test.go).
#
#   bash differential.sh --base <rev> [--head <rev>] [--corpus <file.jsonl|dir>]... [--out <dir>] [--rendering-reported]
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
# Needs go, bun and jq, and `bun install` run in the repository.
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
repo=$(git -C "$gen" rev-parse --show-toplevel)
base="" head="" out="" rendering_reported=0
corpora=()
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --corpus) corpora+=("$2"); shift 2 ;;
    --out) out=$2; shift 2 ;;
    --rendering-reported) rendering_reported=1; shift ;;
    *) echo "differential.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] || { echo "differential.sh: --base <rev> is required" >&2; exit 2; }
out=${out:-$(mktemp -d)}
mkdir -p "$out"

corpus=$out/corpus.jsonl
# Collect the corpus alongside both test builds and, on CI, the test2json build.
collectCorpus() {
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
}
collectCorpus &
pids=($!)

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
  (cd "$tree" && GOWORK=off go test -c -o "$out/$1.test" .)
}
build base "$base" drop-judgment &
pids+=($!)
build head "$head" &
pids+=($!)

# Each test binary's run keeps its test2json events where RUNNER_TEMP is set, as on a CI runner:
# $RUNNER_TEMP/untraced-test-events/differential-<dump-base|dump-head|compare>.jsonl, the events
# `go test -json` writes, which the job's step "Upload the untraced test events" uploads. They are
# kept apart from $RUNNER_TEMP/go-test-events, where .github/scripts/go-test.sh keeps every other
# go test's of a job ci-ok needs: its tracer does not see a binary this script runs itself, and
# that directory's upload (.github/actions/go-test-events-upload) holds each package that ran tests
# there to the record of what the tracer saw. Where RUNNER_TEMP is set the binary runs with
# -test.v=test2json, the test2json binary is built once, and package is this package's import
# path, which test2json writes as each event's Package; elsewhere the binary runs with -test.v.
events=${RUNNER_TEMP:+$RUNNER_TEMP/untraced-test-events}
verbose=-test.v
if [ -n "$events" ]; then
  mkdir -p "$events"
  verbose=-test.v=test2json
  module=$(cd "$pmdoc/../../.." && pwd)
  package=$(sed -n 's/^module //p' "$module/go.mod")/${pmdoc#"$module/"}
  (cd "$pmdoc" && GOWORK=off go build -o "$out/test2json" cmd/test2json) &
  pids+=($!)
fi

waitAll() {
  local failed=0
  for pid in "$@"; do wait "$pid" || failed=1; done
  return "$failed"
}
waitAll "${pids[@]}"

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
# Where RUNNER_TEMP is set keepEvents turns a run's output into its events in $events with the
# test2json binary and prints each event's output, the text -test.v prints; elsewhere it passes
# the output on. Either way each run's log reads the same lines, and a failing binary's status is
# the run's: pipefail keeps it through the pipes after it.
# packages/proof-editor/scripts/parity-fuzz.ts, the parity fuzz of envoy-go-checks, keeps the
# test2json events of its own run of this package's test binary in the same directory, in its file
# parity-fuzz-dump.jsonl, so a reader of which tests a job ran reads the two alike.
keepEvents() { # <name>: a run's output on standard input, its text on standard output
  if [ -z "$events" ]; then cat; return; fi
  "$out/test2json" -t -p "$package" | tee "$events/differential-$1.jsonl" \
    | jq --unbuffered -j 'select(.Action == "output") | .Output'
}
# Each test binary runs verbose, so its result line names the test: each dump's goes to its
# log and is printed after it, each prefixed with its side, and the comparison's is printed as it
# runs, so a CI log reads `--- PASS: TestDifferentialDump` twice and `--- PASS:
# TestDifferentialCompare` once.
pids=()
for side in base head; do
  PMDOC_DIFF_CORPUS=$corpus PMDOC_DIFF_ENGINE=$out/engine.jsonl PMDOC_DIFF_OUT=$out/$side.jsonl \
    "$out/$side.test" -test.run '^TestDifferentialDump$' -test.count=1 -test.timeout=0 "$verbose" 2>&1 \
    | keepEvents "dump-$side" > "$out/$side.log" &
  pids+=($!)
done
dumped=0
waitAll "${pids[@]}" || dumped=1
for side in base head; do
  sed -n "s/^--- /$side: --- /p" "$out/$side.log"
done
[ "$dumped" = 0 ] || { tail -n 20 "$out"/base.log "$out"/head.log >&2; exit 1; }
pids=()
for side in base head; do
  engineRead "$out/$side.jsonl" "$out/$side-engine.jsonl" render engine_render &
  pids+=($!)
done
waitAll "${pids[@]}"
# The comparison is the whole point of the run, and a head binary that holds no judgment runs no
# test here and still exits 0 (`testing: warning: no tests to run`), so the driver reads its
# output: no gate line is a failure, whatever the test binary's status.
compare=0
PMDOC_DIFF_CORPUS=$corpus PMDOC_DIFF_ENGINE=$out/engine.jsonl PMDOC_DIFF_BASE=$out/base.jsonl PMDOC_DIFF_HEAD=$out/head.jsonl \
  PMDOC_DIFF_BASE_ENGINE=$out/base-engine.jsonl PMDOC_DIFF_HEAD_ENGINE=$out/head-engine.jsonl \
  PMDOC_DIFF_ENGINE_READONLY=$out/engine-readonly.jsonl \
  PMDOC_DIFF_RENDERING_REPORTED=$rendering_reported \
  PMDOC_DIFF_REPORT=$out/report.jsonl \
  "$out/head.test" -test.run '^TestDifferentialCompare$' -test.count=1 -test.timeout=0 "$verbose" \
  2>&1 | keepEvents compare | tee "$out/compare.log" || compare=$?
if ! grep -q '^GATE ' "$out/compare.log"; then
  echo "differential.sh: the comparison judged nothing (no GATE line in $out/compare.log): the head binary holds no TestDifferentialCompare" >&2
  exit 1
fi
exit "$compare"
