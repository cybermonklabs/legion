import { deepStrictEqual } from "node:assert";
import { canonicalTree, dropMintedIds, stableJSON } from "./canonical.ts";
import { createParityEngine, DISPLAY_POLICIES, type JSONNode, type ReadPolicy } from "./engine.ts";
import { records } from "./jsonl.ts";

const [root, inputsPath, serverPath] = process.argv.slice(2);
if (!root || !inputsPath || !serverPath) {
  throw new Error("usage: display-policies-check.ts <head> <inputs.jsonl> <server.jsonl>");
}
const inputs = [...records<{ id: string; md: string }>(inputsPath)];
const server = new Map(
  [...records<{ id: string; reads: Record<string, { tree?: JSONNode }> }>(serverPath)].map((row) => [
    row.id,
    row,
  ])
);
deepStrictEqual([...server.keys()], inputs.map(({ id }) => id));
let failed = false;
for (const kind of ["host", "headless"] as const) {
  const engine = await createParityEngine(root, kind);
  const normalize = (tree: JSONNode, md: string) =>
    stableJSON(canonicalTree(dropMintedIds(tree, md), engine.schema));
  const reading = (md: string, policy: ReadPolicy) => {
    const answer = engine.read(md, policy);
    return "doc" in answer ? normalize(answer.doc, md) : stableJSON(answer);
  };
  for (const [mode, policy] of Object.entries(DISPLAY_POLICIES)) {
    let misplacedWitness: string | undefined;
    let strictWitness: string | undefined;
    let mismatches = 0;
    for (const { id, md } of inputs) {
      const tree = server.get(id)?.reads[mode]?.tree;
      if (!tree) throw new Error(`${id}: server gave no ${mode} display tree`);
      const expected = normalize(tree, md);
      const actual = reading(md, policy);
      if (actual !== expected) {
        console.error(`FAIL ${kind} ${mode}: ${id}: run ${actual}, server ${expected}`);
        mismatches++;
      }
      if (reading(md, { ...policy, displayMisplaced: false }) !== expected) {
        misplacedWitness ??= id;
      }
      if (mode === "display_version" && reading(md, { ...policy, typedBlocks: "strict" }) !== expected) {
        strictWitness ??= id;
      }
    }
    if (mismatches > 0) failed = true;
    else console.log(`ok ${kind} ${mode}: ${inputs.length} readings equal the server`);
    if (!misplacedWitness) throw new Error(`${kind} ${mode}: displayMisplaced control changed no reading`);
    console.log(`ok ${kind} ${mode}: displayMisplaced off changes ${misplacedWitness}`);
    if (mode === "display_version") {
      if (!strictWitness) throw new Error(`${kind}: strict Version control changed no reading`);
      console.log(`ok ${kind} ${mode}: strict typed blocks change ${strictWitness}`);
    }
  }
}
process.exitCode = failed ? 1 : 0;
