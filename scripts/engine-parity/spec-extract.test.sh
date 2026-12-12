#!/usr/bin/env bash
set -euo pipefail

base="" head=""
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    *) echo "spec-extract.test.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] || { echo "spec-extract.test.sh: --base <revision> is required" >&2; exit 2; }
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
out=$(mktemp -d "${TMPDIR:-/tmp}/parity-spec-test.XXXXXX")
worktrees=()
source "$tool/lib.sh"
cleanup() {
  local tree
  for tree in "${worktrees[@]}"; do git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; done
  rm -rf "$out"
}
trap cleanup EXIT

if [ -z "$head" ]; then
  head=$repo
elif [ ! -d "$head" ]; then
  checkout head "$head"
  head=$out/head-worktree
fi
(cd "$head/packages/proof-editor" && bun run build:engine) > "$out/engine-build.log" 2>&1 ||
  { echo "spec-extract.test.sh: the head engine build failed" >&2; cat "$out/engine-build.log" >&2; exit 1; }
build_caller_dump base "$base" judge
build_caller_dump head "$head" api cgo
build_caller_dump head "$head" judge cgo
inputs=$tool/fixtures/spec-extract.jsonl
caller_dump "$out/base-judge.test" TestEngineParitySpecExtract "$inputs" "$out/base-spec.jsonl"
caller_dump "$out/head-api.test" TestEngineParitySpecOutlines "$inputs" "$out/outlined.jsonl"
caller_dump "$out/head-judge.test" TestEngineParitySpecExtract "$out/outlined.jsonl" "$out/head-spec.jsonl"

jq -s -e --slurpfile inputs "$inputs" '
  length == 5 and all(.[]; .facts.spec_extract.refusal == null) and
  .[0].facts.spec_extract.value == "Whole.\n" and
  .[1].facts.spec_extract.value == $inputs[1].md and
  .[2].facts.spec_extract.value == $inputs[2].md and
  .[3].facts.spec_extract.value == "## Summary\n\nChosen.\n\n### Detail\n\nMore." and
  .[4].facts.spec_extract.value == ""
' "$out/base-spec.jsonl" > /dev/null
echo "ok the baseline broker returns its original extracts for every spec input"

jq -s -e '
  length == 5 and all(.[]; .facts.spec_extract.refusal == null) and
  .[0].facts.spec_extract.value == "Whole.\n" and
  .[1].facts.spec_extract.value == "Summary\n-------\n\nChosen." and
  .[2].facts.spec_extract.value == "## **Summary**\n\nChosen." and
  .[3].facts.spec_extract.value == "## Summary\n\nChosen.\n\n### Detail\n\nMore." and
  .[4].facts.spec_extract.value == ""
' "$out/head-spec.jsonl" > /dev/null
echo "ok the head broker cuts the same server answer at the shared parser's outline"

printf '%s\n' '{"id":"missing-outline","source":"fixture:spec-extract","md":"## Summary\n\nChosen.\n"}' > "$out/missing.jsonl"
caller_dump "$out/head-judge.test" TestEngineParitySpecExtract "$out/missing.jsonl" "$out/missing-out.jsonl"
jq -e '.facts.spec_extract.refusal != null and .facts.spec_extract.value == null' "$out/missing-out.jsonl" > /dev/null
echo "ok a head answer without an outline produces no model-visible extract"

printf '%s\n' '{"id":"bad-outline","source":"fixture:spec-extract","md":"Short.","outline":[{"level":2,"words":"Summary","from":99,"to":100}]}' > "$out/bad.jsonl"
caller_dump "$out/head-judge.test" TestEngineParitySpecExtract "$out/bad.jsonl" "$out/bad-out.jsonl"
jq -e '.facts.spec_extract.refusal != null and .facts.spec_extract.value == null' "$out/bad-out.jsonl" > /dev/null
echo "ok the broker refuses a server outline whose byte ranges do not index its markdown"

bun - "$tool" "$out" "$inputs" <<'TS'
import { join } from "node:path";
const [tool, out, inputs] = process.argv.slice(2);
const { READY, DONE } = await import(join(tool, "serve.ts"));
async function start(binary, test) {
  const proc = Bun.spawn([binary, "-test.run", `^${test}$`, "-test.count=1", "-test.timeout=0"], {
    env: { ...process.env, ENGINE_PARITY_SERVE: "1", DISPATCH_TEST_DATABASE_URL: undefined, DISPATCH_TEST_DATABASE_URL_FROM: undefined },
    stdin: "pipe", stdout: "pipe", stderr: "inherit",
  });
  const lines = (async function* () {
    const decoder = new TextDecoder();
    let held = "";
    for await (const part of proc.stdout) {
      held += decoder.decode(part, { stream: true });
      for (;;) {
        const end = held.indexOf("\n");
        if (end < 0) break;
        yield held.slice(0, end);
        held = held.slice(end + 1);
      }
    }
  })();
  async function next(prefix) {
    for (;;) {
      const line = await lines.next();
      if (line.done) throw Error("caller protocol ended before its reply");
      if (line.value.startsWith(prefix)) return;
    }
  }
  await next(READY);
  return {
    async call(input, output) {
      proc.stdin.write(`${JSON.stringify({ in: input, out: output })}\n`);
      await proc.stdin.flush();
      await next(DONE);
    },
    async close() {
      proc.stdin.end();
      if (await proc.exited !== 0) throw Error("caller process failed");
    },
  };
}
const base = await start(join(out, "base-judge.test"), "TestEngineParitySpecExtract");
const outline = await start(join(out, "head-api.test"), "TestEngineParitySpecOutlines");
const head = await start(join(out, "head-judge.test"), "TestEngineParitySpecExtract");
for (let chunk = 0; chunk < 2; chunk++) {
  const baseOut = join(out, `base-rpc-${chunk}.jsonl`);
  const outlined = join(out, `outline-rpc-${chunk}.jsonl`);
  const headOut = join(out, `head-rpc-${chunk}.jsonl`);
  await base.call(inputs, baseOut);
  await outline.call(inputs, outlined);
  await head.call(outlined, headOut);
  for (const [actual, expected] of [[baseOut, "base-spec.jsonl"], [outlined, "outlined.jsonl"], [headOut, "head-spec.jsonl"]]) {
    if (await Bun.file(actual).text() !== await Bun.file(join(out, expected)).text()) throw Error("persistent caller changed its answer");
  }
}
await head.call(join(out, "bad.jsonl"), join(out, "bad-rpc.jsonl"));
if (await Bun.file(join(out, "bad-rpc.jsonl")).text() !== await Bun.file(join(out, "bad-out.jsonl")).text()) throw Error("persistent caller changed its refusal");
await Promise.all([base.close(), outline.close(), head.close()]);
console.log("ok caller processes reuse their engines across chunks with exact answers and refusals");
TS

if [ -n "${ENGINE_PARITY_TEST_ARTIFACTS:-}" ]; then
  mkdir -p "$ENGINE_PARITY_TEST_ARTIFACTS"
  cp "$out/base-spec.jsonl" "$out/head-spec.jsonl" "$out/outlined.jsonl" \
    "$out/missing-out.jsonl" "$out/bad-out.jsonl" "$ENGINE_PARITY_TEST_ARTIFACTS/"
fi
