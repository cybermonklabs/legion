// slash-inputs.ts - c-html-unquoted-slash's constructed inputs: each tree of the one shared set
// file (SLASH_TREES, the rollout sets of check (4)) with its seed Markdown as its own text, read as
// the file stands in the tree a run reads, and the reader rows of check (1) to (3)
// (fixtures/html-unquoted-slash-reader-rows.json). Nothing here fixes how many there are.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { JSONNode } from "./engine.ts";

export const SLASH_TREES = "packages/proof-editor/tests/fixtures/html-unquoted-slash-trees.json";

export interface SlashTree {
  name: string;
  seed: string;
  input: JSONNode;
}

export type SlashInput =
  | { id: string; source: string; md: string }
  | { id: string; source: string; tree: JSONNode };

/** The shared file's two sets, by the name the inputs carry. */
export function slashTrees(root: string): [string, SlashTree[]][] {
  const file = JSON.parse(readFileSync(join(root, SLASH_TREES), "utf8")) as {
    htmlNodeTrees: SlashTree[];
    literalTextTrees: SlashTree[];
  };
  return [
    ["html", file.htmlNodeTrees],
    ["literal", file.literalTextTrees],
  ];
}

export function slashInputs(root: string): SlashInput[] {
  const inputs: SlashInput[] = [];
  const rows = JSON.parse(
    readFileSync(join(import.meta.dir, "fixtures/html-unquoted-slash-reader-rows.json"), "utf8")
  ) as { readerRows: { tag: string; position: string; markdown: string }[] };
  for (const [index, row] of rows.readerRows.entries()) {
    const id = `probe:html-slash:${String(index).padStart(2, "0")}:${row.position}:${row.tag}`;
    inputs.push({ id, source: "probe:html-slash", md: row.markdown });
  }
  for (const [set, trees] of slashTrees(root)) {
    for (const tree of trees) {
      inputs.push({
        id: `probe:html-slash-tree:${set}:${tree.name}`,
        source: "probe:html-slash-tree",
        tree: tree.input,
      });
      inputs.push({
        id: `probe:html-slash-tree-written:${set}:${tree.name}`,
        source: "probe:html-slash-tree-written",
        md: tree.seed,
      });
    }
  }
  return inputs;
}
