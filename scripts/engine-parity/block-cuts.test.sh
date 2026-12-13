#!/usr/bin/env bash
set -euo pipefail
base="" head=""
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    *) echo "block-cuts.test.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] && [ -n "$head" ] || { echo "block-cuts.test.sh: --base and --head are required" >&2; exit 2; }
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
out=$(mktemp -d "${TMPDIR:-/tmp}/parity-cuts-test.XXXXXX")
worktrees=()
source "$tool/lib.sh"
cleanup() {
  local tree
  for tree in "${worktrees[@]}"; do git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; done
  rm -rf "$out"
}
trap cleanup EXIT
if [ ! -d "$head" ]; then
  checkout head "$head"
  head=$out/head-worktree
fi
(cd "$head/packages/proof-editor" && bun run build:engine) > "$out/engine-build.log" 2>&1 ||
  { cat "$out/engine-build.log" >&2; exit 1; }
build_caller_dump base "$base" api
build_caller_dump head "$head" api cgo
caller_dump "$out/base-api.test" TestEngineParityItemCorpora /dev/null "$out/item-corpus.jsonl"
[ "$(wc -l < "$out/item-corpus.jsonl")" -eq 8218 ]
echo "ok the base emits all 8218 item-corpus inputs"
cat "$out/item-corpus.jsonl" "$tool/fixtures/block-cuts.jsonl" > "$out/inputs.jsonl"
caller_dump "$out/base-api.test" TestEngineParityBlockCuts "$out/inputs.jsonl" "$out/base-cuts.jsonl"
caller_dump "$out/head-api.test" TestEngineParityBlockCuts "$out/inputs.jsonl" "$out/head-cuts.jsonl"
bun - "$tool" "$out" <<'TS'
import { join } from "node:path";
const [tool, out] = process.argv.slice(2);
const { compareBlockCuts } = await import(join(tool, "block-cuts.ts"));
const { records } = await import(join(tool, "jsonl.ts"));
const candidates = records(join(out, "head-cuts.jsonl"));
const counts = { inputs: 0, texts: 0, blocks: 0, bytesOnly: 0, treeChanged: 0, refusalChanged: 0, splitChanged: 0, inPlaceMismatch: 0, trailingWhitespaceCodeLines: 0, trailingWhitespaceTexts: 0 };
const changed = [];
for (const base of records(join(out, "base-cuts.jsonl"))) {
  const head = candidates.next().value;
  if (base.id !== head?.id) throw Error("cut records do not follow the inputs");
  const result = compareBlockCuts(base, head);
  counts.inputs++;
  if (result.counts) {
    counts.texts++;
    if (result.counts.trailingWhitespaceCodeLines > 0) counts.trailingWhitespaceTexts++;
    for (const key of Object.keys(result.counts)) counts[key] += result.counts[key];
    if ([...result.fields, ...result.diagnostics].some(([, difference]) => difference !== undefined)) changed.push({ id: base.id, counts: result.counts, fields: result.fields, diagnostics: result.diagnostics, base, head });
  }
}
if (counts.inputs !== 8224 || counts.blocks === 0) throw Error("the cut dump did not cover its input classes");
await Bun.write(join(out, "cut-differences.json"), JSON.stringify(changed));
await Bun.write(join(out, "cut-counts.json"), JSON.stringify(counts));
console.log(`ok exact cut comparison: ${JSON.stringify(counts)}`);
TS
printf 'not json\n' > "$out/wrong.jsonl"
if caller_dump "$out/head-api.test" TestEngineParityBlockCuts "$out/wrong.jsonl" "$out/wrong.out"; then
  echo "FAIL the caller accepted non-JSON input" >&2
  exit 1
fi
echo "ok the caller rejects non-JSON input"
if [ -n "${ENGINE_PARITY_TEST_ARTIFACTS:-}" ]; then
  mkdir -p "$ENGINE_PARITY_TEST_ARTIFACTS"
  cp "$out/cut-counts.json" "$out/cut-differences.json" "$out/item-corpus.jsonl" "$ENGINE_PARITY_TEST_ARTIFACTS/"
fi
