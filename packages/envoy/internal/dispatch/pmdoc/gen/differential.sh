#!/usr/bin/env bash
set -euo pipefail

gen=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
pmdoc=$(dirname "$gen")
base="" base_given=0 head="" out="" no_base=0
base_build="" base_build_given=0 head_test="" head_test_given=0 built=0
base_editor="" head_editor="" head_writer="" generated=0 only_new_texts=0 in_full=0 at_main=""
corpora=() seed_of=() judge=()
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; base_given=1; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --base-build) base_build=$2; base_build_given=1; shift 2 ;;
    --head-test) head_test=$2; head_test_given=1; shift 2 ;;
    --base-editor) base_editor=$2; shift 2 ;;
    --head-editor) head_editor=$2; shift 2 ;;
    --head-writer) head_writer=$2; shift 2 ;;
    --corpus) corpora+=("$2"); shift 2 ;;
    --generated) generated=$2; shift 2 ;;
    --seed-of) seed_of+=(--seed-of "$2"); shift 2 ;;
    --only-new-texts) only_new_texts=1; shift ;;
    --in-full) in_full=1; shift ;;
    --no-base) no_base=1; shift ;;
    --at-main) at_main=$2; shift 2 ;;
    --fail-on-main) judge+=(--fail-on-main); shift ;;
    --out) out=$2; shift 2 ;;
    *) echo "differential.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
if [ -n "$at_main" ] && [ "$(cat "$at_main")" != main ]; then
  echo "differential.sh: this run is not of main, so it judged nothing"
  exit 0
fi
if [ "$base_build_given" = 1 ] || [ "$head_test_given" = 1 ]; then
  if [ "$head_test_given" != 1 ] || [ "$base_build_given" = "$no_base" ]; then
    echo "differential.sh: --head-test goes with Bazel's build of the base, --base-build, or with --no-base" >&2
    exit 2
  fi
  if [ "$base_given" = 1 ] || [ -n "$head" ] || [ -n "${CI_COMPARISON_KIND+set}" ]; then
    echo "differential.sh: --base-build names the base and --head-test the head, so it takes no --base, --head or CI_COMPARISON_KIND" >&2
    exit 2
  fi
  if [ "$base_build_given" = 1 ]; then
    [ -f "$base_build/state" ] && [ -r "$base_build/state" ] ||
      { echo "differential.sh: --base-build names $base_build, which holds no readable state" >&2; exit 2; }
    state=$(cat "$base_build/state")
    case $state in
      base)
        [ -s "$base_build/pmdoc.test" ] && [ -x "$base_build/pmdoc.test" ] ||
          { echo "differential.sh: the change base's state is base, and $base_build holds no built pmdoc.test" >&2; exit 2; }
        [ -s "$base_editor/gen/editor.js" ] ||
          { echo "differential.sh: the change base's state is base, and --base-editor names no built editor: '$base_editor'" >&2; exit 2; }
        ;;
      none) no_base=1 ;;
      unset)
        echo "differential.sh: the change base's state is unset: set LEGION_BASE_SHA=<commit> or CI_COMPARISON_KIND=none before bazel test (bazel/change_base.bzl)" >&2
        exit 2
        ;;
      *)
        echo "differential.sh: $base_build/state holds '$state', and a change base's state is base, none or unset" >&2
        exit 2
        ;;
    esac
  fi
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
if [ "$built" = 0 ]; then
  repo=$(git -C "$gen" rev-parse --show-toplevel)
fi
if [ "$no_base" = 1 ]; then
  [ "$in_full" = 0 ] || { echo "differential.sh: --in-full counts the faults of both sides, and this run has no base" >&2; exit 2; }
  echo "differential.sh: no base: the head alone is read and judged" >&2
fi
out=${out:-$(mktemp -d)}
mkdir -p "$out"

build() {
  local tree=$pmdoc
  if [ -n "$2" ]; then
    local root=$out/$1-tree
    rm -rf "$root" && mkdir -p "$root"
    git -C "$repo" archive "$2" packages/envoy | tar -x -C "$root"
    tree=$root/packages/envoy/internal/dispatch/pmdoc
    cp "$pmdoc/differential_test.go" "$tree/"
    rm -f "$tree/differential_gate_test.go"
  fi
  (cd "$tree" && GOWORK=off go test -tags testhooks -c -o "$out/$1.test" .)
}
if [ "$built" = 1 ]; then
  if [ "$no_base" = 0 ]; then cp "$base_build/pmdoc.test" "$out/base.test"; fi
  cp "$head_test" "$out/head.test"
else
  if [ "$no_base" = 0 ]; then build base "$base"; fi
  build head "$head"
fi

bundleBase() {
  local root=$out/base-tree package
  git -C "$repo" archive "$base" packages/proof-editor packages/contracts packages/design | tar -x -C "$root"
  ln -sfn "$repo/node_modules" "$root/node_modules"
  for package in packages/proof-editor packages/contracts packages/design packages/envoy/internal/dispatch/pmdoc/gen; do
    if [ -d "$repo/$package/node_modules" ]; then cp -a "$repo/$package/node_modules" "$root/$package/"; fi
  done
  cp "$gen"/{args,differential,headless-writer,lines,page-window,page-writer}.ts "$root/packages/envoy/internal/dispatch/pmdoc/gen/"
  bash "$gen/editor-build.sh" "$root" "$1"
}

if [ -z "$head_editor" ]; then
  head_editor=$out/head-editor
  bash "$gen/editor-build.sh" "$(cd "$pmdoc/../../../../.." && pwd)" "$head_editor"
fi
head_writer=${head_writer:-$head_editor/gen/writer.js}
if [ "$no_base" = 0 ] && [ -z "$base_editor" ]; then
  base_editor=$out/base-editor
  bundleBase "$base_editor"
fi

for side in head{,/written} base{,/written} base-read{,/written}; do
  for file in corpus shown editor written back server; do
    rm -f "$out/$side/$file.jsonl" "$out/$side/$file.jsonl".{log,in.*,out.*} "$out/$side/$file.log"
  done
done
rm -f "$out/report.jsonl"
corpus=$out/corpus.jsonl
: > "$corpus"
if [ "$only_new_texts" = 0 ]; then
  bun "$gen/corpus-texts.ts" "$pmdoc/testdata" corpus corpus-display diffcorpus > "$corpus"
fi
for path in "${corpora[@]}"; do
  if [ -d "$path" ]; then files=("$path"/*.jsonl); else files=("$path"); fi
  for file in "${files[@]}"; do
    jq -c --arg file "$(basename "$file" .jsonl)" '{id: ($file + ":" + (.id | tostring)), md: .md}' "$file" >> "$corpus"
  done
done
if [ "$generated" != 0 ]; then
  from=$base_editor/testdata
  if [ "$no_base" = 1 ]; then from=$pmdoc/testdata; fi
  if [ "${#seed_of[@]}" = 0 ]; then
    if [ "$no_base" = 1 ]; then seed_of=(--seed-of "$out/head.test"); else seed_of=(--seed-of "$out/base.test" --seed-of "$base_editor/gen/editor.js"); fi
  fi
  bun "$gen/corpus-texts.ts" "$from" corpus diffcorpus > "$out/changed-from.jsonl"
  bun "$gen/new-texts.ts" --count "$generated" "${seed_of[@]}" "$out/changed-from.jsonl" >> "$corpus"
fi
echo "corpus: $(wc -l < "$corpus") documents in $out" >&2

waitAll() {
  local failed=0
  for pid in "$@"; do wait "$pid" || failed=1; done
  return "$failed"
}

said() {
  awk 'NR <= 12 { print; next } { last[NR] = $0 } END { for (n = NR > 32 ? NR - 19 : 13; n <= NR; n++) print last[n] }' "$1" >&2
}

shards=${PMDOC_DIFF_SHARDS:-$(( $(nproc) / 4 > 0 ? $(nproc) / 4 : 1 ))}
editorRead() {
  local editor=$1 in=$2 result=$3
  shift 3
  split -n "l/$shards" -d -a 3 "$in" "$result.in."
  local pids=()
  for part in "$result".in.*; do
    bun "$editor" "$part" "${part/.in./.out.}" "$@" 2>> "$result.log" &
    pids+=($!)
  done
  waitAll "${pids[@]}" || { said "$result.log"; return 1; }
  cat "$result".out.* > "$result"
  rm -f "$result".in.* "$result".out.*
}

serverRead() {
  PMDOC_DIFF_CORPUS=$2 PMDOC_DIFF_ENGINE=$3 PMDOC_DIFF_OUT=$4/server.jsonl \
    "$1" -test.run '^TestDifferentialDump$' -test.count=1 -test.timeout=0 > "$4/server.log" 2>&1 ||
    { said "$4/server.log"; return 1; }
}

editorReads() {
  local editor=$1 texts=$2 into=$3
  mkdir -p "$into"
  editorRead "$editor/gen/editor.js" "$texts" "$into/shown.jsonl" md --read-only &
  local pids=($!)
  editorRead "$editor/gen/editor.js" "$texts" "$into/editor.jsonl" md
  waitAll "${pids[@]}"
}

bothWrite() {
  local editor=$1 writer=$2 server=$3 texts=$4 into=$5 page=""
  if [ "$writer" = "$editor/gen/writer.js" ]; then
    page=$editor/gen/page-writer.js
    if cmp -s "$page" "$writer"; then page=$writer; fi
  fi
  bun "$gen/editor-writes.ts" "$editor/schema/blocks.json" "$writer" "$page" "$into/editor.jsonl" "$into/written.jsonl" &
  local pids=($!)
  serverRead "$server" "$texts" "$into/editor.jsonl" "$into"
  waitAll "${pids[@]}"
  editorRead "$editor/gen/editor.js" "$into/server.jsonl" "$into/back.jsonl" render &
  pids=($!)
  mkdir -p "$into/written"
  bun "$gen/judge.ts" --written "$into" > "$into/written/corpus.jsonl"
  editorRead "$editor/gen/editor.js" "$into/written/corpus.jsonl" "$into/written/editor.jsonl" md
  serverRead "$server" "$into/written/corpus.jsonl" "$into/written/editor.jsonl" "$into/written"
  waitAll "${pids[@]}"
}

compareTexts() {
  local texts=$1 at=$2 again=$2/base-read pids=()
  editorReads "$head_editor" "$texts" "$at/head"
  if [ "$no_base" = 0 ]; then
    mkdir -p "$at/base"
    serverRead "$out/base.test" "$texts" "$at/head/editor.jsonl" "$at/base" &
    pids+=($!)
  fi
  bothWrite "$head_editor" "$head_writer" "$out/head.test" "$texts" "$at/head"
  waitAll "${pids[@]}"
  if [ "$no_base" = 0 ]; then
    mkdir -p "$again"
    if [ "$in_full" = 1 ]; then cp "$texts" "$again/corpus.jsonl"; else bun "$gen/judge.ts" --faults "$at" > "$again/corpus.jsonl"; fi
    if [ -s "$again/corpus.jsonl" ]; then
      editorReads "$base_editor" "$again/corpus.jsonl" "$again"
      bothWrite "$base_editor" "$base_editor/gen/writer.js" "$out/base.test" "$again/corpus.jsonl" "$again"
    fi
  fi
  status=0
  bun "$gen/judge.ts" "${judge[@]}" "$at" > "$at/said" || status=$?
  [ "$status" -le 1 ] && [ -s "$at/said" ] || exit 2
}

if [ "$no_base" = 1 ]; then judge+=(--no-base); fi
compareTexts "$corpus" "$out"
cat "$out/said"
bun -e 'const rows=(await Bun.file(process.argv[1]).text()).split("\n").filter(Boolean).map((l)=>JSON.parse(l)); const key=(r)=>JSON.stringify(r.head.doc??r.head.md); rows.sort((a,b)=>(a.state===b.state?key(a).length-key(b).length:a.state<b.state?1:-1)); for(const r of rows.slice(0,500)) console.log("@@ "+JSON.stringify([r.state,r.kind,r.head.id,r.head.doc??r.head.md,{server:r.head.text,page:r.head.written?.text,refusal:r.head.refusal.slice(0,200),written:r.head.written?.refusal?.slice(0,200)}]).slice(0,1500));' "$out/report.jsonl"
if [ "$in_full" = 1 ]; then
  in_full=0
  for side in base head; do
    alone=$out/$side-alone read=$side
    if [ "$side" = base ]; then read=base-read; fi
    mkdir -p "$alone"
    ln -sfn "../$read" "$alone/head"
    ln -sfn ../corpus.jsonl "$alone/corpus.jsonl"
    echo "the $side alone:"
    bun "$gen/judge.ts" --no-base "$alone" || status=1
  done
fi
[ "$status" = 1 ] || exit 0
rm -rf "$out/shorter"
for round in 0 1 2 3; do
  shorter=$out/shorter/$round
  mkdir -p "$shorter"
  bun "$gen/shorten.ts" "$out" > "$shorter/corpus.jsonl"
  [ -s "$shorter/corpus.jsonl" ] || break
  compareTexts "$shorter/corpus.jsonl" "$shorter"
done
bun "$gen/shorten.ts" --keep "$out"
exit 1
