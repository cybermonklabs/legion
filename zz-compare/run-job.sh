#!/usr/bin/env bash
# run-job.sh <root> <out>: the whole comparison, for a build Job, from the checkout at <root>.
#   1. bun collect: each case's key in both boxes, writing the editor's documents to render;
#   2. go test TestRenderBlocks in <root>/packages/envoy/internal/dispatch/pmdoc: pmdoc.Render of
#      each document, the Markdown the server stores;
#   3. bun compare, with the stand-in's getMarkdown() (compare-stand-in/, its gate only reported)
#      and then with Go's renderings (compare-go/, whose summary is this script's output).
# Everything goes under <out>, which must hold no earlier run's records. SHARDS=n runs n collect
# processes at once (default 1); TEXTS=<regex> presses the keys only in the texts whose id it
# matches (run.ts --texts), and then both comparisons run with --partial, whose gate reads
# PARTIAL, never PASS. It exits 0 only when the Go comparison's gate passes, which needs the whole
# generated set, each case once, and no case that differs in a way named.ts does not name; 1 when
# that gate fails, 3 when it reads PARTIAL with no failing case among those compared, each once
# every output is written; and non-zero when a step fails.
set -uo pipefail

if [ $# -ne 2 ]; then
  echo "usage: run-job.sh <root> <out>" >&2
  exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd) || exit 2
root=$(cd "$1" && pwd) || exit 2
mkdir -p "$2" || exit 2
out=$(cd "$2" && pwd) || exit 2
shards=${SHARDS:-1}
pmdoc=$root/packages/envoy/internal/dispatch/pmdoc

if compgen -G "$out/records-*-of-*.jsonl" >/dev/null; then
  echo "$out holds an earlier run's records; give run-job.sh a new directory" >&2
  exit 2
fi
if [ ! -f "$pmdoc/render_blocks_test.go" ]; then
  echo "$pmdoc has no render_blocks_test.go, the Go step's test" >&2
  exit 2
fi
if [ ! -d "$root/node_modules" ]; then
  echo "== bun install in $root"
  (cd "$root" && bun install --frozen-lockfile) || exit 1
fi

echo "== collect: $shards shard(s)"
SECONDS=0
cd "$root/packages/proof-editor" || exit 2
pids=()
for shard in $(seq 1 "$shards"); do
  bun "$here/run.ts" collect --root "$root" --out "$out" --shard "$shard/$shards" ${TEXTS:+--texts "$TEXTS"} \
    >"$out/collect-$shard-of-$shards.log" 2>&1 &
  pids+=("$!")
done
failed=0
for index in "${!pids[@]}"; do
  if ! wait "${pids[$index]}"; then
    echo "collect shard $((index + 1))/$shards failed; its log:" >&2
    cat "$out/collect-$((index + 1))-of-$shards.log" >&2
    failed=1
  fi
done
[ "$failed" -eq 0 ] || exit 1
grep -h '^shard ' "$out"/collect-*-of-"$shards".log
echo "collect: ${SECONDS} s"

echo "== go test TestRenderBlocks in $pmdoc ($(go version))"
SECONDS=0
cd "$pmdoc" || exit 2
for shard in $(seq 1 "$shards"); do
  name=$shard-of-$shards
  # -count=1: a cached pass would run no test and write no renderings.
  PMDOC_RENDER_BLOCKS_IN=$out/documents-$name.json \
    PMDOC_RENDER_BLOCKS_OUT=$out/renderings-$name.json \
    go test -count=1 -run '^TestRenderBlocks$' . || {
    echo "go test failed for documents-$name.json" >&2
    exit 1
  }
  [ -f "$out/renderings-$name.json" ] || {
    echo "go test wrote no renderings-$name.json (did TestRenderBlocks skip?)" >&2
    exit 1
  }
done
echo "go: ${SECONDS} s"

cd "$root/packages/proof-editor" || exit 2
partial=${TEXTS:+--partial}
echo "== compare --stand-in (getMarkdown), in $out/compare-stand-in"
# compare exits non-zero when its gate does not pass, once it has written its outputs; a run that
# printed no gate line failed before it could compare.
bun "$here/run.ts" compare --root "$root" --out "$out" --stand-in $partial >"$out/compare-stand-in.log" 2>&1
if ! grep -q '^GATE: ' "$out/compare-stand-in.log"; then
  cat "$out/compare-stand-in.log" >&2
  exit 1
fi
grep '^GATE: ' "$out/compare-stand-in.log" | sed 's/^/stand-in /'
echo "== compare --go (pmdoc.Render)"
bun "$here/run.ts" compare --root "$root" --out "$out" --go $partial
exit $?
