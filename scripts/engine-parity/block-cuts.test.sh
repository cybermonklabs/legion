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
const counts = { inputs: 0, texts: 0, blocks: 0, bytesOnly: 0, treeChanged: 0, refusalChanged: 0, splitChanged: 0, fieldsChanged: 0, inPlaceMismatch: 0, trailingWhitespaceCodeLines: 0, trailingWhitespaceTexts: 0 };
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
bun "$tool/cut-report.ts" --inputs "$out/inputs.jsonl" --base "$out/base-cuts.jsonl" --head "$out/head-cuts.jsonl" --out "$out/final-callers.jsonl"

# Two different chunks, then the first again, through each side's long-lived process: the answers
# equal the batch dump's, each chunk's caches held its trees, the repeat holds no more than its
# first reading (nothing of the second chunk stayed), and the head's repeat pays no engine build.
head -n 3 "$tool/fixtures/block-cuts.jsonl" > "$out/chunk-a.jsonl"
tail -n +4 "$tool/fixtures/block-cuts.jsonl" > "$out/chunk-b.jsonl"
for side in base head; do
  for chunk in a b; do
    caller_dump "$out/$side-api.test" TestEngineParityBlockCuts "$out/chunk-$chunk.jsonl" "$out/$side-batch-$chunk.jsonl"
  done
done
bun - "$tool" "$out" <<'TS'
import { join } from "node:path";
const [tool, out] = process.argv.slice(2);
const { startServer } = await import(join(tool, "serve.ts"));
for (const side of ["base", "head"]) {
  const server = await startServer([join(out, `${side}-api.test`), "-test.run", "^TestEngineParityBlockCuts$", "-test.count=1", "-test.timeout=0"]);
  let cpu = server.ready.cpu;
  const chunks = [];
  for (const [index, chunk] of ["a", "b", "a"].entries()) {
    const output = join(out, `${side}-rpc-${index}.jsonl`);
    const usage = await server.call({ in: join(out, `chunk-${chunk}.jsonl`), out: output });
    if ((await Bun.file(output).text()) !== (await Bun.file(join(out, `${side}-batch-${chunk}.jsonl`)).text()))
      throw Error(`the ${side} process changed chunk ${index}'s answer`);
    chunks.push({ held: usage.held, cpu: usage.cpu - cpu });
    cpu = usage.cpu;
  }
  await server.close();
  const [first, second, again] = chunks;
  if (!(first.held > 0 && second.held > 0)) throw Error(`the ${side} process reported no cache it held: ${JSON.stringify(chunks)}`);
  if (again.held > first.held) throw Error(`the ${side} process kept an earlier chunk's trees: ${JSON.stringify(chunks)}`);
  if (side === "head" && !(2 * again.cpu < first.cpu)) throw Error(`the head process built its engine again: ${JSON.stringify(chunks)}`);
  console.log(`ok the ${side} cut process drops each chunk's caches and keeps its engine: ${JSON.stringify(chunks)}`);
}
TS
if [ -n "${ENGINE_PARITY_TEST_ARTIFACTS:-}" ]; then
  mkdir -p "$ENGINE_PARITY_TEST_ARTIFACTS"
  cp "$out/cut-counts.json" "$out/cut-differences.json" "$out/item-corpus.jsonl" "$out/inputs.jsonl" \
    "$out/base-cuts.jsonl" "$out/head-cuts.jsonl" "$out/final-callers.jsonl" "$ENGINE_PARITY_TEST_ARTIFACTS/"
fi
