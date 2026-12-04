#!/usr/bin/env bash
# The pmdoc differential: one corpus read at two revisions, each rendering read back by Go and by
# the browser editor's engine, and the head judged against the base (differential_test.go).
#
#   bash differential.sh --base <rev> [--head <rev>] [--corpus <file.jsonl|dir>]... [--generated [--corpora-only]] [--out <dir>] [--rendering-reported]
#   bash differential.sh --base <rev> [--head <rev>] [--out <dir>] --write-refusals
#
# --base and --head are git revisions of this repository (a jj commit id is one); --head defaults
# to the working tree. The in-repo corpus (testdata/corpus/*.md and testdata/corpus-display/*.md)
# is always read; each --corpus adds a JSONL file of {"id", "md"} lines, or every *.jsonl in a
# directory, ids prefixed with the file's name. It prints the counts and exits non-zero when
# any GATE count is above zero. With --rendering-reported, churn, engine-tree churn and lost
# fixed points are REPORTED instead of gating. Every flagged document is in <out>/report.jsonl.
#
# Every document read is judged (differential_gate_test.go says how): <out>/sources.tsv holds one
# `<prefix>\t<count>` line for corpus, corpus-display and each --corpus file (its name less
# .jsonl), the documents this script put in <out>/corpus.jsonl, and the comparison prints
# `JUDGED <prefix> <n>` for each and fails where one differs. Each engine's refusals, and the
# editing engine's read-backs of gate (b), pass where testdata/engine-exceptions.json lists them:
# the working tree's file judges the inputs, the head's renderings and the read-backs, and the
# base's (<out>/base-engine-exceptions.json, or the working tree's where the base has none) the
# base's renderings. --write-refusals is that file's one writer: it reads the in-repository corpus
# alone, writes every refusal of every reading and every read-back of gate (b) of the head's side
# to the working tree's file, and then runs the comparison against it. The comparison's
# environment is <out>/compare.env, to source to run <out>/head.test again.
#
# --generated adds the generated shapes. Each generator of the table below (generators) writes
# <out>/generated/<family>.jsonl, <family> being its file's name less -corpus.ts, and that
# directory is read as a --corpus directory is, so a document's id is <family>:<the generator's
# id>. The table is the inventory of gen/*-corpus.ts: the run fails, naming the file, when one is
# not in it, and, naming the family, when a generator writes no document. --corpora-only, with
# --generated, exits 0 once the generated files pass that check, before any build. Every run
# first prints the commit and tree it reads and the base it was given, then each phase's time.
#
# Four of its gates are not base-against-head. The cross-reader gates hold Go's display read
# (ReadForDisplay) against the browser's engines over the head alone. The display read does not
# exist at every revision, and this script copies only differential_test.go into the base
# revision, so the base has nothing to compare; and the question those two gates answer is not
# whether the head moved but whether Go and the browser read one text the same way, which is what
# the display read is for. The read-only engine reads what DisplayLatest must read
# (engine-readonly.jsonl), and the editing engine what DisplayVersion must. The read-back gates
# (a) and (b) hold the editing engine's readings of the head's render and engine_render against
# the trees they were rendered from: both revisions' renderings are read with the head's engine,
# so a wrong reading of a rendering costs both the same and no base-against-head gate sees it.
#
# Needs go, bun and jq, and `bun install` run in the repository.
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
repo=$(git -C "$gen" rev-parse --show-toplevel)
base="" head="" out="" rendering_reported=0
corpora=()
generated=0 corpora_only=0 write_refusals=0
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --corpus) corpora+=("$2"); shift 2 ;;
    --out) out=$2; shift 2 ;;
    --rendering-reported) rendering_reported=1; shift ;;
    --generated) generated=1; shift ;;
    --corpora-only) corpora_only=1; shift ;;
    --write-refusals) write_refusals=1; shift ;;
    *) echo "differential.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] || { echo "differential.sh: --base <rev> is required" >&2; exit 2; }
[ "$corpora_only" = 0 ] || [ "$generated" = 1 ] || { echo "differential.sh: --corpora-only needs --generated" >&2; exit 2; }
[ "$write_refusals" = 0 ] || { [ "${#corpora[@]}" = 0 ] && [ "$generated" = 0 ]; } || { echo "differential.sh: --write-refusals reads the in-repository corpus alone: no --corpus or --generated" >&2; exit 2; }
echo "differential.sh: reads $(git -C "$repo" rev-parse HEAD) tree $(git -C "$repo" rev-parse 'HEAD^{tree}') base $base" >&2
# took <phase>: prints the seconds since the previous phase ended.
phase=$SECONDS
took() {
  echo "differential.sh: $1 took $((SECONDS - phase)) s" >&2
  phase=$SECONDS
}
out=${out:-$(mktemp -d)}
mkdir -p "$out"

# The generators --generated runs, one row each: the script in gen/ and the arguments after the
# file it writes. Each count is its generator's committed default (exhaustive-corpus.ts has none):
# the six write 45,369 documents, and with the in-repository corpus's 218 a run took 187 s on two
# CPUs, the two builds 45 s of it.
generators=(
  # Its default: 20,000 runs of delimiter pieces, each in one of the blocks and spans they reach.
  'delimiter-corpus.ts 20000'
  # Its default: 8,000 bare URLs, and a quarter as many again written as explicit links (10,000).
  'url-corpus.ts 8000'
  # Its default: 8,000 texts of backslash escapes and character references.
  'reference-corpus.ts 8000'
  # Its default: 4,000 indented code blocks, each in one of the containers it can end in.
  'indented-code-corpus.ts 4000'
  # A fixed set of 2,005 documents, which takes no count.
  'leaf-marks-corpus.ts'
  # No default: every string of one to five of ~ \ * a, 1,364 documents (six would be 5,460).
  'exhaustive-corpus.ts 5 ~ \ * a'
)
# generate: checks that the table names every gen/*-corpus.ts, then writes each row's file under
# <out>/generated and prints its count of documents. It fails naming each file the table lacks,
# and each family that wrote no document.
generate() {
  local dir=$out/generated entry script family file count total=0 failed=0
  local -a words
  local -A listed=()
  for entry in "${generators[@]}"; do
    read -ra words <<< "$entry"
    listed[${words[0]}]=1
  done
  for script in "$gen"/*-corpus.ts; do
    script=$(basename "$script")
    if [ -z "${listed[$script]:-}" ]; then
      echo "differential.sh: gen/$script is not in the table of generators (generators, in gen/differential.sh)" >&2
      failed=1
    fi
  done
  [ "$failed" = 0 ] || return 1
  rm -rf "$dir" && mkdir -p "$dir"
  for entry in "${generators[@]}"; do
    read -ra words <<< "$entry"
    script=${words[0]} family=${words[0]%-corpus.ts}
    file=$dir/$family.jsonl
    bun "$gen/$script" "$file" "${words[@]:1}"
    count=0
    if [ -f "$file" ]; then count=$(grep -c . "$file" || true); fi
    echo "generated: $file $count" >&2
    total=$((total + count))
    if [ "$count" = 0 ]; then
      echo "differential.sh: the generated family $family (gen/$script) wrote no document" >&2
      failed=1
    fi
  done
  echo "generated shapes: $total" >&2
  return "$failed"
}
if [ "$generated" = 1 ]; then
  generate
  took generation
  [ "$corpora_only" = 0 ] || exit 0
  corpora+=("$out/generated")
fi

# corpus.jsonl, and sources.tsv: each file's prefix and the count of documents it put there.
corpus=$out/corpus.jsonl sources=$out/sources.tsv
: > "$corpus"
: > "$sources"
for directory in corpus corpus-display; do
  count=0
  for file in "$pmdoc/testdata/$directory"/*.md; do
    jq -Rsc --arg id "$directory:$(basename "$file" .md)" '{id: $id, md: .}' "$file" >> "$corpus"
    count=$((count + 1))
  done
  printf '%s\t%s\n' "$directory" "$count" >> "$sources"
done
for path in "${corpora[@]}"; do
  if [ -d "$path" ]; then files=("$path"/*.jsonl); else files=("$path"); fi
  for file in "${files[@]}"; do
    count=$(jq -c --arg file "$(basename "$file" .jsonl)" '{id: ($file + ":" + (.id | tostring)), md: .md}' "$file" | tee -a "$corpus" | wc -l)
    printf '%s\t%s\n' "$(basename "$file" .jsonl)" "$count" >> "$sources"
  done
done
echo "corpus: $(wc -l < "$corpus") documents in $out" >&2
took corpus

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
build base "$base" drop-judgment
took "base build"
build head "$head"
took "head build"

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
took "editing-engine read"
# The third pass: the same corpus through the read-only engine, which is what a reader is shown
# and what the head's display read is held to (the cross-reader gate, above).
engineRead "$corpus" "$out/engine-readonly.jsonl" md --read-only
took "read-only-engine read"
pids=()
for side in base head; do
  PMDOC_DIFF_CORPUS=$corpus PMDOC_DIFF_ENGINE=$out/engine.jsonl PMDOC_DIFF_OUT=$out/$side.jsonl \
    "$out/$side.test" -test.run '^TestDifferentialDump$' -test.count=1 -test.timeout=0 > "$out/$side.log" 2>&1 &
  pids+=($!)
done
waitAll "${pids[@]}" || { tail -n 20 "$out"/base.log "$out"/head.log >&2; exit 1; }
took dumps
pids=()
for side in base head; do
  engineRead "$out/$side.jsonl" "$out/$side-engine.jsonl" render engine_render &
  pids+=($!)
done
waitAll "${pids[@]}"
took "render reads"
# Each revision's engine-exceptions.json: the working tree's, as the corpus is the working tree's,
# and the base's own, or the working tree's where the base has none.
exceptions=$pmdoc/testdata/engine-exceptions.json
base_exceptions=$out/base-engine-exceptions.json
exceptions_at=packages/envoy/internal/dispatch/pmdoc/testdata/engine-exceptions.json
if git -C "$repo" cat-file -e "$base:$exceptions_at" 2> /dev/null; then
  git -C "$repo" show "$base:$exceptions_at" > "$base_exceptions"
else
  base_exceptions=$exceptions
fi
echo "differential.sh: engine exceptions: $exceptions judges the inputs and the head, $base_exceptions the base" >&2
compare_env=(
  "PMDOC_DIFF_CORPUS=$corpus" "PMDOC_DIFF_ENGINE=$out/engine.jsonl" "PMDOC_DIFF_BASE=$out/base.jsonl" "PMDOC_DIFF_HEAD=$out/head.jsonl"
  "PMDOC_DIFF_BASE_ENGINE=$out/base-engine.jsonl" "PMDOC_DIFF_HEAD_ENGINE=$out/head-engine.jsonl"
  "PMDOC_DIFF_ENGINE_READONLY=$out/engine-readonly.jsonl"
  "PMDOC_DIFF_SOURCES=$sources"
  "PMDOC_DIFF_ENGINE_EXCEPTIONS=$exceptions" "PMDOC_DIFF_BASE_ENGINE_EXCEPTIONS=$base_exceptions"
  "PMDOC_DIFF_RENDERING_REPORTED=$rendering_reported"
  "PMDOC_DIFF_REPORT=$out/report.jsonl"
)
# The comparison's environment, so that a run of "$out/head.test" -test.run
# '^TestDifferentialCompare$' after sourcing it compares the same files again.
printf 'export %q\n' "${compare_env[@]}" > "$out/compare.env"
if [ "$write_refusals" = 1 ]; then
  env "${compare_env[@]}" "PMDOC_DIFF_WRITE_EXCEPTIONS=$exceptions" \
    "$out/head.test" -test.run '^TestDifferentialCompare$' -test.count=1 -test.timeout=0 \
    2>&1 | tee "$out/write-refusals.log"
  took "refusals write"
fi
# The comparison is the whole point of the run, and a head binary that holds no judgment runs no
# test here and still exits 0 (`testing: warning: no tests to run`), so the driver reads its
# output: no gate line is a failure, whatever the test binary's status.
compare=0
env "${compare_env[@]}" "$out/head.test" -test.run '^TestDifferentialCompare$' -test.count=1 -test.timeout=0 \
  2>&1 | tee "$out/compare.log" || compare=$?
took comparison
if ! grep -q '^GATE ' "$out/compare.log"; then
  echo "differential.sh: the comparison judged nothing (no GATE line in $out/compare.log): the head binary holds no TestDifferentialCompare" >&2
  exit 1
fi
exit "$compare"
