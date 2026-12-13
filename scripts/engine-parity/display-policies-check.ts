import { deepStrictEqual } from "node:assert";
import { canonicalTree, dropMintedIds, stableJSON } from "./canonical.ts";
import { createParityEngine, DISPLAY_POLICIES, type JSONNode } from "./engine.ts";
import { records } from "./jsonl.ts";

const [root, inputsPath, serverPath, control] = process.argv.slice(2);
if (
  !root ||
  !inputsPath ||
  !serverPath ||
  (control !== undefined && control !== "without-misplaced" && control !== "strict-version")
) {
  throw new Error(
    "usage: display-policies-check.ts <head> <inputs.jsonl> <server.jsonl> [without-misplaced|strict-version]"
  );
}
const inputs = [...records<{ id: string; md: string }>(inputsPath)];
const server = new Map(
  [...records<{ id: string; reads: Record<string, { tree?: JSONNode }> }>(serverPath)].map((row) => [
    row.id,
    row,
  ])
);
deepStrictEqual(
  [...server.keys()],
  inputs.map(({ id }) => id)
);
const engine = await createParityEngine(root);
let failed = false;
for (const [mode, original] of Object.entries(DISPLAY_POLICIES)) {
  const policy = { ...original };
  if (control === "without-misplaced") delete policy.displayMisplaced;
  if (control === "strict-version" && mode === "display_version") policy.typedBlocks = "strict";
  let mismatches = 0;
  for (const { id, md } of inputs) {
    const tree = server.get(id)?.reads[mode]?.tree;
    if (!tree) throw new Error(`${id}: server gave no ${mode} display tree`);
    const answer = engine.read(md, policy);
    const expected = stableJSON(canonicalTree(dropMintedIds(tree, md), engine.schema));
    const actual =
      "doc" in answer
        ? stableJSON(canonicalTree(dropMintedIds(answer.doc, md), engine.schema))
        : stableJSON(answer);
    if (actual !== expected) {
      console.error(`difference\t${mode}\t${id}\trun ${actual}\tserver ${expected}`);
      mismatches++;
    }
  }
  if (mismatches > 0) failed = true;
  else console.log(`ok ${mode}: ${inputs.length} readings equal the server`);
}
process.exitCode = failed ? 1 : 0;
