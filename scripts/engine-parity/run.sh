#!/usr/bin/env bash
# The engine-parity run: pmdoc at a base revision against the editor's engine (stage 1) or
# against pmdoc at a head revision (stage 2), on the same inputs, every difference sorted by kind
# (README.md).
#
#   bash run.sh --base <rev> [--head <rev|dir>] [--stage 1|2] [--counts-only] [--out <dir>]
#       [--sets corpus,splices,inventories,generated,tests,operations] [--inputs <file.jsonl>]
#       [--shards <n>] [--engine auto|host|headless] [--negative-control]
#   bash run.sh --production --base <rev> [--head <rev|dir>] [--stage 1|2]
#       [--scratch <dir>] [--budget <seconds>] [--workers <n>] [--job]
#   bash run.sh --sizes [--scratch <dir>] [--budget <seconds>] [--job] [--explain]
#
# --base and --head are git revisions of this repository (a jj commit id is one), or for --head a
# directory holding a checkout with `bun install` done; --head defaults to this checkout. Stage 1
# runs the Go dump at the base and the engine dump in the head; stage 2 runs the Go dump at both.
# --negative-control runs stage 1 on the corpus a second time with the engine's strict read
# taking soft breaks as `line`, and fails unless that run counts a difference of kind (c).
#
# --production reads Dispatch's stored texts a bounded chunk at a time (production.ts, through
# production.sh's read-only statements) and runs stage 2 by default: each caller's answer from
# pmdoc at the base against pmdoc at the head, with the base engine's trees for the stored-text
# classes. Each invocation does what fits in --budget seconds (170 by default, inside an issue
# pod's 3-minute rule) and exits 3 where work remains: run the same command again, with the same
# --scratch (a directory under $TMPDIR by default), to go on. The first invocations build the two
# Go dumps and a worktree of the base, a step each where time allows; then production.ts plans
# and reads. It exits 0 with the totals once every text is read, and removes the scratch
# directory then. However an invocation ends, the files that hold texts go first. It prints counts
# only, every name from the closed vocabulary of closed.ts. It needs the read-only login of
# Dispatch's database, which only INFRA's pods hold (README.md, "Production"). --workers runs
# that many pipelines at once, where the measured memory allows (1 by default; a count above 1
# only as INFRA approved it). --job lifts the 170-second cap on --budget, for a Job whose
# whole-run limit INFRA approved; without it, a budget above 170 seconds is for a scratch
# database alone.
#
# --sizes reads, with the same login and the same bounds, each source class's texts and bytes and
# its distinct texts and bytes by MD5, and prints those counts alone (sizes.ts); --explain prints
# its statements' plans instead.
#
# Needs go, bun, jq, git and split (--sizes: bun and psql). Where clang is on PATH (or CC names a
# compiler), the head's dump builds with CGO_ENABLED=1, CC and CXX, as a head whose pmdoc runs the
# engine through cgo needs; ENGINE_PARITY_HEAD_PREBUILD, where set, is a command run in the
# archive's tree before the build (for example, copying the engine bundle built from the full
# head tree into the archive).
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
base="" head="" stage="" counts_only=0 out="" sets="corpus,splices,inventories,generated,tests,operations"
inputs="" shards="" engine=auto negative=0 production=0 scratch="" budget=170
workers=1 job=0 sizes=0 explain=0
original_args=("$@")
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --stage) stage=$2; shift 2 ;;
    --counts-only) counts_only=1; shift ;;
    --out) out=$2; shift 2 ;;
    --sets) sets=$2; shift 2 ;;
    --inputs) inputs=$2; shift 2 ;;
    --shards) shards=$2; shift 2 ;;
    --engine) engine=$2; shift 2 ;;
    --negative-control) negative=1; shift ;;
    --production) production=1; shift ;;
    --scratch) scratch=$2; shift 2 ;;
    --budget) budget=$2; shift 2 ;;
    --workers) workers=$2; shift 2 ;;
    --job) job=1; shift ;;
    --sizes) sizes=1; shift ;;
    --explain) explain=1; shift ;;
    *) echo "run.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done

# A read of production's stored texts: the whole invocation, builds, checkpoint and cleanup
# included, runs under timeout(1), which signals its own process group at the budget; the inner
# run's trap removes the files that hold texts first. A build cut short is built again by the next
# invocation, from Go's cache. Returns in the timed run; the caller's shell exits with its status.
bounded_invocation() { # <name>
  if [ -z "${ENGINE_PARITY_DATABASE_URL:-}" ] && [ "$job" != 1 ] && [ "$budget" -gt 170 ]; then
    echo "$1: refuses an invocation budget above 170 seconds without --job" >&2
    exit 2
  fi
  if [ "${ENGINE_PARITY_TIMED:-0}" != 1 ]; then
    ENGINE_PARITY_TIMED=1 timeout --signal=TERM --kill-after=5s "${budget}s" \
      bash "$0" "${original_args[@]}" &
    timed=$!
    # A signal to this shell goes on to the timed run's group, whose trap cleans up.
    trap 'kill -TERM "$timed" 2> /dev/null' TERM INT HUP
    status=0
    wait "$timed" || status=$?
    while kill -0 "$timed" 2> /dev/null; do wait "$timed" || status=$?; done
    case $status in
      124 | 137 | 143) echo "$1: resumable: the invocation reached its time limit" >&2; exit 3 ;;
      *) exit "$status" ;;
    esac
  fi
  started=$SECONDS
  scratch=${scratch:-${TMPDIR:-/tmp}/engine-parity-$1}
  mkdir -p "$scratch"
  scratch=$(cd "$scratch" && pwd)
  exec {scratch_lock}>"$scratch/lock"
  if ! flock -n "$scratch_lock"; then
    echo "$1: refuses another simultaneous invocation" >&2
    exit 2
  fi
}

if [ "$sizes" = 1 ]; then
  if [ -n "$base$head$out$inputs" ] || [ "$production" = 1 ] || [ "$negative" = 1 ]; then
    echo "run.sh: --sizes takes no --base, --head, --out, --inputs, --production or --negative-control" >&2
    exit 2
  fi
  for command in bun psql; do
    command -v "$command" > /dev/null || { echo "run.sh: $command is not on PATH" >&2; exit 2; }
  done
  bounded_invocation sizes
  worker=""
  # The one answer file holds keys and hashes, never a text; it goes however the run ends.
  trap 'rm -f "$scratch/page.tsv"' EXIT
  trap 'if [ -n "$worker" ]; then kill -KILL "$worker" 2> /dev/null || true; fi; rm -f "$scratch/page.tsv"; exit 143' TERM INT HUP
  explain_option=()
  [ "$explain" = 1 ] && explain_option=(--explain)
  # In the background, so that a signal reaches the trap while it runs.
  bun "$tool/sizes.ts" --scratch "$scratch" --budget "$((budget - (SECONDS - started)))" "${explain_option[@]}" &
  worker=$!
  status=0
  wait "$worker" || status=$?
  worker=""
  if [ "$status" = 0 ] && [ "$explain" != 1 ]; then rm -rf "$scratch"; fi
  exit "$status"
fi

[ -n "$base" ] || { echo "run.sh: --base <rev> is required" >&2; exit 2; }
if [ -z "$stage" ]; then
  if [ "$production" = 1 ]; then stage=2; else stage=1; fi
fi
case $stage in 1 | 2) ;; *) echo "run.sh: --stage is 1 or 2" >&2; exit 2 ;; esac
for command in go bun jq git split; do
  command -v "$command" > /dev/null || { echo "run.sh: $command is not on PATH" >&2; exit 2; }
done
shards=${shards:-$(nproc)}
worktrees=()
# The steps: checkout, build_dump, go_dump and engine_dump.
source "$tool/lib.sh"
if [ -n "${ENGINE_PARITY_CALLER_DATABASE_URL:-}" ]; then
  python3 "$tool/caller-database.py"
fi

if [ "$production" = 1 ]; then
  # A production run prints aggregate counts alone; no directory, input file or control of the
  # caller's.
  if [ -n "$out" ] || [ -n "$inputs" ] || [ "$negative" = 1 ]; then
    echo "run.sh: --production takes no --out, --inputs or --negative-control" >&2
    exit 2
  fi
  command -v psql > /dev/null || { echo "run.sh: psql is not on PATH" >&2; exit 2; }
  bounded_invocation production
  out=$scratch/build
  mkdir -p "$out"
  shards=1
  worker=""
  # The chunks' files that hold texts (the database's answers, the inputs) go first, then their
  # dumps, which hold trees; the builds and the checkpoint, which hold none, stay for a resume.
  remove_texts() {
    rm -f "$scratch/work/page.tsv" "$scratch"/work/chunk-*/dump-inputs.jsonl
    rm -rf "$scratch/work"
  }
  on_signal() {
    remove_texts
    if [ -n "$worker" ]; then kill -KILL "$worker" 2> /dev/null || true; fi
    remove_texts
    exit 143
  }
  trap remove_texts EXIT
  trap on_signal TERM INT HUP
  resumable() {
    echo "production: resumable: run the same command again" >&2
    exit 3
  }
  # A step a time, where the budget allows one more: each build holds no text and stays.
  if [ ! -x "$out/base.test" ]; then
    build_dump base "$base"
    echo "production: built the base's dump in $((SECONDS - started)) s" >&2
  fi
  if [ -z "$head" ]; then
    head_tree=$repo
  elif [ -d "$head" ]; then
    head_tree=$(cd "$head" && pwd)
  else
    head_tree=$out/head-worktree
    if [ ! -d "$head_tree" ]; then
      [ $((SECONDS - started)) -lt "$budget" ] || resumable
      checkout head "$head"
    fi
  fi
  if [ ! -x "$out/head-api.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    (cd "$head_tree/packages/proof-editor" && bun run build:engine) > "$out/engine-build.log" 2>&1 ||
      { echo "production: the head engine build failed" >&2; exit 1; }
  fi
  head_test=()
  if [ "$stage" = 2 ]; then
    if [ ! -x "$out/head.test" ]; then
      [ $((SECONDS - started)) -lt "$budget" ] || resumable
      build_dump head "$head_tree" cgo
      echo "production: built the head's dump in $((SECONDS - started)) s" >&2
    fi
    head_test=(--head-test "$out/head.test")
  fi
  if [ ! -d "$out/base-worktree" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    checkout base "$base"
    echo "production: installed the base's worktree in $((SECONDS - started)) s" >&2
  fi
  replacement=()
  if [ ! -s "$out/replacement-base.jsonl" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_ops_dump base
    ops_dump "$out/base-ops.test" "$tool/fixtures/html-replacement.jsonl" "$out/replacement-base.tmp"
    mv "$out/replacement-base.tmp" "$out/replacement-base.jsonl"
  fi
  replacement+=(--replacement-reference "$out/replacement-base.jsonl")
  if [ "$stage" = 2 ]; then
    if [ ! -s "$out/replacement-head.jsonl" ]; then
      [ $((SECONDS - started)) -lt "$budget" ] || resumable
      build_ops_dump head cgo
      ops_dump "$out/head-ops.test" "$tool/fixtures/html-replacement.jsonl" "$out/replacement-head.tmp"
      mv "$out/replacement-head.tmp" "$out/replacement-head.jsonl"
    fi
    replacement+=(--replacement-candidate "$out/replacement-head.jsonl")
  fi
  if [ -n "${ENGINE_PARITY_CALLER_DATABASE_URL:-}" ] && [ ! -x "$out/head-ops.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_caller_dump head "$head_tree" api cgo
    build_ops_dump head cgo
  fi
  if [ ! -x "$out/base-api.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_caller_dump base "$base" api
  fi
  if [ ! -x "$out/head-api.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_caller_dump head "$head_tree" api cgo
  fi
  if [ ! -x "$out/base-judge.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_caller_dump base "$base" judge
  fi
  if [ ! -x "$out/head-judge.test" ]; then
    [ $((SECONDS - started)) -lt "$budget" ] || resumable
    build_caller_dump head "$head_tree" judge cgo
  fi
  left=$((budget - (SECONDS - started)))
  [ "$left" -gt 0 ] || resumable
  # In the background, so that a signal reaches the trap while it runs.
  bun "$tool/production.ts" --scratch "$scratch" --stage "$stage" --root "$head_tree" \
    --base-test "$out/base.test" "${head_test[@]}" --browser-root "$out/base-worktree" \
    --cut-base-test "$out/base-api.test" --cut-head-test "$out/head-api.test" \
    --spec-base-test "$out/base-judge.test" --spec-head-test "$out/head-judge.test" \
    --docs-base-test "$out/base-ops.test" --docs-head-test "$out/head-ops.test" \
    --engine "$engine" --budget "$left" --workers "$workers" "${replacement[@]}" &
  worker=$!
  status=0
  wait "$worker" || status=$?
  worker=""
  remove_texts
  if [ "$status" = 0 ]; then
    # Complete: nothing of the run stays.
    for tree in "$out/base-worktree" "$out/head-worktree"; do
      if [ -d "$tree" ]; then git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; fi
    done
    rm -rf "$scratch"
  fi
  exit "$status"
fi

cleanup() {
  local tree
  for tree in "${worktrees[@]}"; do git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; done
}
trap cleanup EXIT
out=${out:-$(mktemp -d "${TMPDIR:-/tmp}/engine-parity.XXXXXX")}
mkdir -p "$out"
echo "run.sh: files in $out" >&2

# The head: the engine's tree for stage 1, the second Go dump's for stage 2.
if [ -z "$head" ]; then
  head_tree=$repo
elif [ -d "$head" ]; then
  head_tree=$(cd "$head" && pwd)
else
  head_tree=$out/head-worktree
  checkout head "$head"
fi
(cd "$head_tree/packages/proof-editor" && bun run build:engine) > "$out/engine-build.log" 2>&1 ||
  { echo "engine-parity: the head engine build failed ($out/engine-build.log)" >&2; exit 1; }
build_caller_dump base "$base" api

# The inputs: texts and trees in inputs.jsonl, document-edit operations apart in
# ops-inputs.jsonl, which the operation dumps take.
: > "$out/ops-inputs.jsonl"
if [ -n "$inputs" ]; then
  cp "$inputs" "$out/inputs.jsonl"
else
  mkdir -p "$out/sets"
  bun "$tool/test-sources.ts" --root "$head_tree" --base "$base" \
    --sources "$tool/test-sources.txt" > "$out/test-sources.txt"
  base_tests=()
  if [[ ",$sets," == *,tests,* ]]; then
    # The tests set reads its files at the base too, so a test the change deletes or rewrites
    # keeps its inputs: each path of test-sources.txt up to its first pattern, from the base.
    mkdir -p "$out/tests-base-tree"
    while read -r pattern; do
      path=$(sed -E 's#/[^/]*[][*?].*$##' <<< "$pattern")
      { git -C "$repo" archive "$base" -- "$path" 2> /dev/null | tar -x -C "$out/tests-base-tree" 2> /dev/null; } || true
    done < "$out/test-sources.txt"
    base_tests=(--base-root "$out/tests-base-tree")
  fi
  generators=()
  if [[ ",$sets," == *,generated,* ]]; then
    mkdir -p "$out/generators-base-tree"
    git -C "$repo" archive "$base" packages/envoy/internal/dispatch/pmdoc/gen |
      tar -x -C "$out/generators-base-tree"
    generators=(--generator-root "$out/generators-base-tree")
  fi
  bun "$tool/collect-inputs.ts" --root "$head_tree" "${base_tests[@]}" "${generators[@]}" \
    --test-sources "$out/test-sources.txt" --out "$out/sets" --sets "$sets"
  : > "$out/inputs.jsonl"
  for set in ${sets//,/ }; do
    if [ "$set" = operations ]; then
      cat "$out/sets/$set.jsonl" >> "$out/ops-inputs.jsonl"
    else
      cat "$out/sets/$set.jsonl" >> "$out/inputs.jsonl"
    fi
  done
  if [[ ",$sets," == *,tests,* ]]; then
    caller_dump "$out/base-api.test" TestEngineParityItemCorpora /dev/null "$out/item-corpus.jsonl"
    cat "$out/item-corpus.jsonl" >> "$out/inputs.jsonl"
  fi
fi
echo "run.sh: $(wc -l < "$out/inputs.jsonl") inputs, $(wc -l < "$out/ops-inputs.jsonl") operations" >&2

build_dump base "$base"
go_dump "$out/base.test" "$out/inputs.jsonl" "$out/base.jsonl"
if [ "$stage" = 1 ]; then
  engine_dump "$head_tree" "$out/inputs.jsonl" "$out/candidate.jsonl"
else
  build_dump head "$head_tree" cgo
  go_dump "$out/head.test" "$out/inputs.jsonl" "$out/candidate.jsonl"
fi
# The mixed build: main's dump of the bytes the head stores each text as, where they differ.
bun "$tool/mixed-inputs.ts" "$out/inputs.jsonl" "$out/candidate.jsonl" "$out/mixed-inputs.jsonl"
: > "$out/mixed.jsonl"
[ -s "$out/mixed-inputs.jsonl" ] && go_dump "$out/base.test" "$out/mixed-inputs.jsonl" "$out/mixed.jsonl"

build_caller_dump base "$base" judge
caller_dump "$out/base-judge.test" TestEngineParitySpecExtract "$out/inputs.jsonl" "$out/base-spec.jsonl"
build_caller_dump head "$head_tree" api cgo
caller_dump "$out/head-api.test" TestEngineParitySpecOutlines "$out/inputs.jsonl" "$out/spec-inputs.jsonl"
build_caller_dump head "$head_tree" judge cgo
caller_dump "$out/head-judge.test" TestEngineParitySpecExtract "$out/spec-inputs.jsonl" "$out/candidate-spec.jsonl"
caller_dump "$out/base-api.test" TestEngineParityBlockCuts "$out/inputs.jsonl" "$out/base-cuts.jsonl"
caller_dump "$out/head-api.test" TestEngineParityBlockCuts "$out/inputs.jsonl" "$out/candidate-cuts.jsonl"

compare=(bun "$tool/compare.ts" --stage "$stage" --root "$head_tree" --inputs "$out/inputs.jsonl"
  --reference "$out/base.jsonl" --candidate "$out/candidate.jsonl"
  --spec-reference "$out/base-spec.jsonl" --spec-candidate "$out/candidate-spec.jsonl"
  --cut-reference "$out/base-cuts.jsonl" --cut-candidate "$out/candidate-cuts.jsonl"
  --mixed "$out/mixed.jsonl")
build_ops_dump base
ops_dump "$out/base-ops.test" "$tool/fixtures/html-replacement.jsonl" "$out/replacement-base.jsonl"
compare+=(--replacement-reference "$out/replacement-base.jsonl")
build_ops_dump head cgo
ops_dump "$out/head-ops.test" "$tool/fixtures/html-replacement.jsonl" "$out/replacement-head.jsonl"
compare+=(--replacement-candidate "$out/replacement-head.jsonl")
if [ -n "${ENGINE_PARITY_CALLER_DATABASE_URL:-}" ]; then
  controlled_dump "$out/base-ops.test" "$out/inputs.jsonl" "$out/base-docs.jsonl"
  controlled_dump "$out/head-ops.test" "$out/inputs.jsonl" "$out/head-docs.jsonl"
  compare+=(--docs-reference "$out/base-docs.jsonl" --docs-candidate "$out/head-docs.jsonl")
fi
if [ "$stage" = 2 ]; then
  checkout browser "$base"
  engine_dump "$out/browser-worktree" "$out/inputs.jsonl" "$out/browser.jsonl" --reads parse,display_latest
  compare+=(--browser "$out/browser.jsonl")
fi
if [ -s "$out/ops-inputs.jsonl" ]; then
  ops_dump "$out/base-ops.test" "$out/ops-inputs.jsonl" "$out/base-ops.jsonl"
  compare+=(--ops-inputs "$out/ops-inputs.jsonl" --ops-reference "$out/base-ops.jsonl")
  ops_dump "$out/head-ops.test" "$out/ops-inputs.jsonl" "$out/candidate-ops.jsonl"
  compare+=(--ops-candidate "$out/candidate-ops.jsonl")
fi
if [ "$counts_only" = 1 ]; then
  # Counts per input class, field and kind alone: no class, id, text or example.
  "${compare[@]}" --counts-only
else
  "${compare[@]}" --report "$out/report.jsonl"
fi

if [ "$negative" = 1 ]; then
  # The negative control: the corpus alone, its engine dump with soft breaks read as `line`.
  # The dump's lines follow the inputs', and a line can hold a tree nested past jq's depth limit,
  # so the corpus inputs' line numbers are read from the text of their source field, which
  # collect-inputs.ts writes right after the id.
  awk 'index($0, "\"source\":\"corpus") { print FNR }' "$out/inputs.jsonl" > "$out/control-lines"
  awk 'NR == FNR { keep[$1]; next } FNR in keep' "$out/control-lines" "$out/inputs.jsonl" > "$out/control-inputs.jsonl"
  awk 'NR == FNR { keep[$1]; next } FNR in keep' "$out/control-lines" "$out/base.jsonl" > "$out/control-base.jsonl"
  engine_dump "$head_tree" "$out/control-inputs.jsonl" "$out/control-candidate.jsonl" --strict-soft-breaks line
  echo "run.sh: negative control: the corpus with the engine's strict read taking soft breaks as line" >&2
  bun "$tool/compare.ts" --stage 1 --root "$head_tree" --inputs "$out/control-inputs.jsonl" \
    --reference "$out/control-base.jsonl" --candidate "$out/control-candidate.jsonl" --counts-only \
    --require-kind c
fi
