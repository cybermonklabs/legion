#!/usr/bin/env bash
# The engine-parity run: pmdoc at a base revision against the editor's engine (stage 1) or
# against pmdoc at a head revision (stage 2), on the same inputs, every difference sorted by kind
# (README.md).
#
#   bash run.sh --base <rev> [--head <rev|dir>] [--stage 1|2] [--counts-only] [--out <dir>]
#       [--sets corpus,splices,inventories,generated,tests] [--inputs <file.jsonl>]
#       [--shards <n>] [--engine auto|host|headless] [--negative-control]
#   bash run.sh --production --base <rev> [--head <rev|dir>] [--stage 1|2] [--shards <n>]
#
# --base and --head are git revisions of this repository (a jj commit id is one), or for --head a
# directory holding a checkout with `bun install` done; --head defaults to this checkout. Stage 1
# runs the Go dump at the base and the engine dump in the head; stage 2 runs the Go dump at both.
# --negative-control runs stage 1 on the corpus a second time with the engine's strict read
# taking soft breaks as `line`, and fails unless that run counts a difference of kind (c).
#
# --production reads Dispatch's stored texts with one read-only query per class (production.sh),
# into a `mktemp -d` that a trap removes, and runs stage 2 by default: each caller's answer from
# pmdoc at the base against pmdoc at the head, the display trees served included. It also runs
# the base's engine (a worktree of the base) over the same texts, for the U+0085 boundary class,
# which it recognizes in pmdoc's tree and in that engine's. It prints counts only, every name
# from the closed vocabulary of closed.ts: no text, id, example or message. It needs the
# read-only login of Dispatch's database, which only INFRA's pods hold (README.md, "Production").
#
# Needs go, bun, jq, git and split. Where clang is on PATH (or CC names a compiler), the head's
# dump builds with CGO_ENABLED=1, CC and CXX, as a head whose pmdoc runs the engine through cgo
# needs; ENGINE_PARITY_HEAD_PREBUILD, where set, is a command run in the archive's tree before the
# build (for example, copying the engine bundle built from the full head tree into the archive).
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
base="" head="" stage="" counts_only=0 out="" sets="corpus,splices,inventories,generated,tests"
inputs="" shards="" engine=auto negative=0 production=0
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
    *) echo "run.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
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
cleanup() {
  local tree
  for tree in "${worktrees[@]}"; do git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; done
  if [ "$production" = 1 ]; then rm -rf "$out"; fi
}
trap cleanup EXIT

if [ "$production" = 1 ]; then
  # A production run prints aggregate counts alone, and its texts stay under the directory the
  # trap removes: no directory of the caller's, no input file of the caller's, no control.
  if [ -n "$out" ] || [ -n "$inputs" ] || [ "$negative" = 1 ]; then
    echo "run.sh: --production takes no --out, --inputs or --negative-control" >&2
    exit 2
  fi
  command -v psql > /dev/null || { echo "run.sh: psql is not on PATH" >&2; exit 2; }
  # Every file of a production run is under this directory, which the trap removes however the
  # run ends; nothing the run writes or prints elsewhere holds a stored text.
  out=$(mktemp -d "${TMPDIR:-/tmp}/engine-parity.XXXXXX")
  counts_only=1
else
  out=${out:-$(mktemp -d "${TMPDIR:-/tmp}/engine-parity.XXXXXX")}
  mkdir -p "$out"
  echo "run.sh: files in $out" >&2
fi

# The steps shared with attention.sh.
source "$tool/lib.sh"

# The head: the engine's tree for stage 1, the second Go dump's for stage 2.
if [ -z "$head" ]; then
  head_tree=$repo
elif [ -d "$head" ]; then
  head_tree=$(cd "$head" && pwd)
else
  head_tree=$out/head-worktree
  checkout head "$head"
fi

# The inputs.
if [ "$production" = 1 ]; then
  bash "$tool/production.sh" "$out/inputs.jsonl"
elif [ -n "$inputs" ]; then
  cp "$inputs" "$out/inputs.jsonl"
else
  mkdir -p "$out/sets"
  bun "$tool/collect-inputs.ts" --root "$repo" --out "$out/sets" --sets "$sets"
  : > "$out/inputs.jsonl"
  for set in ${sets//,/ }; do cat "$out/sets/$set.jsonl" >> "$out/inputs.jsonl"; done
fi
echo "run.sh: $(wc -l < "$out/inputs.jsonl") inputs" >&2

build_dump base "$base"
go_dump "$out/base.test" "$out/inputs.jsonl" "$out/base.jsonl"
if [ "$stage" = 1 ]; then
  engine_dump "$head_tree" "$out/inputs.jsonl" "$out/candidate.jsonl"
else
  build_dump head "$head_tree" cgo
  go_dump "$out/head.test" "$out/inputs.jsonl" "$out/candidate.jsonl"
fi

compare=(bun "$tool/compare.ts" --stage "$stage" --root "$head_tree" --inputs "$out/inputs.jsonl"
  --reference "$out/base.jsonl" --candidate "$out/candidate.jsonl")
if [ "$production" = 1 ]; then
  # The base's engine over the same texts: with pmdoc's own trees at the base, it gives the trees
  # of both parsers at the base, in which compare.ts recognizes the U+0085 boundary class.
  checkout base "$base"
  engine_dump "$out/base-worktree" "$out/inputs.jsonl" "$out/browser.jsonl"
  compare+=(--browser "$out/browser.jsonl")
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
