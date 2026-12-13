import { deepStrictEqual } from "node:assert";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { canonicalTree, dropMintedIds, stableJSON } from "./canonical.ts";
import { createParityEngine, DISPLAY_POLICIES, type JSONNode } from "./engine.ts";
import { records } from "./jsonl.ts";

const [root, inputsPath, serverPath, kind, build, control] = process.argv.slice(2);
if (
  !root ||
  !inputsPath ||
  !serverPath ||
  !build ||
  (kind !== "host" && kind !== "headless") ||
  (control !== undefined && control !== "without-misplaced" && control !== "strict-version")
) {
  throw new Error(
    "usage: display-policies-check.ts <head> <inputs.jsonl> <server.jsonl> <host|headless> <build> [without-misplaced|strict-version]"
  );
}
const inputs = [
  ...records<{
    id: string;
    md: string;
    observe?: boolean;
    displayRefusal?: boolean;
  }>(inputsPath),
];
const server = new Map(
  [...records<{ id: string; reads: Record<string, { tree?: JSONNode }> }>(serverPath)].map(
    (row) => [row.id, row]
  )
);
deepStrictEqual(
  [...server.keys()],
  inputs.map(({ id }) => id)
);
const engine = await createParityEngine(root, kind);
deepStrictEqual(engine.kind, kind);
const oracleHost = inputs.some((input) => input.displayRefusal)
  ? kind === "host"
    ? engine
    : await createParityEngine(root, "host")
  : undefined;
const sources = [
  ["adapter", join(import.meta.dir, "engine.ts")],
  ["headless", join(root, "packages/proof-editor/src/lib-headless.ts")],
  ["display", join(root, "packages/proof-editor/src/display-read.ts")],
  ...(kind === "host" || oracleHost
    ? [["host", join(root, "packages/proof-editor/src/engine-host.ts")]]
    : []),
];
console.log(
  `identity\t${kind}\t${build}\t${JSON.stringify(
    Object.fromEntries(
      sources.map(([name, path]) => [
        name,
        createHash("sha256").update(readFileSync(path)).digest("hex"),
      ])
    )
  )}`
);
let failed = false;
for (const [mode, original] of Object.entries(DISPLAY_POLICIES)) {
  const policy = { ...original };
  if (control === "without-misplaced") delete policy.displayMisplaced;
  if (control === "strict-version" && mode === "display_version") policy.typedBlocks = "strict";
  let mismatches = 0;
  for (const { id, md, observe, displayRefusal } of inputs) {
    const tree = server.get(id)?.reads[mode]?.tree;
    if (!tree) throw new Error(`${id}: server gave no ${mode} display tree`);
    const answer = engine.read(md, policy);
    const expected = stableJSON(canonicalTree(dropMintedIds(tree, md), engine.schema));
    const actual =
      "doc" in answer
        ? stableJSON(canonicalTree(dropMintedIds(answer.doc, md), engine.schema))
        : stableJSON(answer);
    if (observe) {
      console.log(`reading\t${kind}\t${build}\t${mode}\t${id}\trun ${actual}\tserver ${expected}`);
    }
    if (displayRefusal) {
      const hostAnswer = kind === "host" ? answer : oracleHost?.read(md, policy);
      const literal = stableJSON(
        canonicalTree(
          {
            type: "doc",
            content: [{ type: "paragraph", content: [{ type: "text", text: md }] }],
          },
          engine.schema
        )
      );
      if (
        hostAnswer &&
        "refusal" in hostAnswer &&
        "refusal" in answer &&
        stableJSON(answer) === stableJSON(hostAnswer) &&
        expected === literal
      )
        continue;
      console.error(
        `difference\t${kind}\t${build}\t${mode}\t${id}\trun ${actual}\thost ${stableJSON(hostAnswer)}\tserver ${expected}`
      );
      mismatches++;
      continue;
    }
    if (actual !== expected) {
      console.error(
        `difference\t${kind}\t${build}\t${mode}\t${id}\trun ${actual}\tserver ${expected}`
      );
      mismatches++;
    }
  }
  if (mismatches > 0) {
    console.error(
      `FAIL ${kind} ${build} ${mode}: ${mismatches} of ${inputs.length} readings differ`
    );
    failed = true;
  } else
    console.log(
      `ok ${kind} ${build} ${mode}: ${inputs.length} ${
        oracleHost
          ? "display outcomes satisfy the host/server contracts"
          : "readings equal the server"
      }`
    );
}
process.exitCode = failed ? 1 : 0;
