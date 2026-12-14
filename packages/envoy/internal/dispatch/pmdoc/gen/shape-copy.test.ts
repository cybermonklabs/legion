import { expect, test } from "bun:test";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import { emptied, tight, withoutShapes } from "./shape-copy.ts";

// compare-writers.ts accepts a changed block that holds a block after a container only where base
// and head write its copy without shapes alike. So the copy must keep every line of the item that
// is not the shape: a head that puts a blank line between an item's words and its sublist writes
// the copy otherwise, and the comparison names the block. Each row is a tight item with words, a
// container (a sublist that opens with words, a quote or a table) and the paragraph `After`. The
// later rows put a block between the sublist and `After`: a list right after the sublist, a quote
// that opens with a list, or a list after an empty paragraph, which deleting the words `X` leaves,
// each of the sublist's kind and of the other. Where a writer takes that list's marker from the
// sublist's (isContainerBeforeBlock), the copy puts its code block after that block, and
// otherwise right after the sublist. The copy, written by the headless engine's writer, must start
// with the original's lines through the one that holds `through`, the last before the code block,
// and go on with that code block.
const rows: readonly (readonly [name: string, markdown: string, through: string])[] = [
  ["a sublist, then a paragraph", "- Parent\n  - Kid\n\n  After\n", "Kid"],
  ["a quote, then a paragraph", "- Parent\n  > Quoted\n\n  After\n", "Quoted"],
  ["a table, then a paragraph", "- Parent\n\n  | head |\n  | - |\n  | cell |\n\n  After\n", "cell"],
  ["a sublist and a list of its kind", "- Parent\n  - Kid\n\n  * Other\n\n  After\n", "Other"],
  [
    "a sublist and a list of the other kind",
    "- Parent\n  - Kid\n\n  1. Other\n\n  After\n",
    "Other",
  ],
  [
    "a sublist and a quote that opens with a list of its kind",
    "- Parent\n  - Kid\n\n  > - Quoted\n\n  After\n",
    "Quoted",
  ],
  [
    "a sublist and a quote that opens with a list of the other kind",
    "- Parent\n  - Kid\n\n  > 1. Quoted\n\n  After\n",
    "Kid",
  ],
  [
    "a sublist, an empty paragraph and a list of its kind",
    "- Parent\n  - Kid\n\n  X\n\n  * Other\n\n  After\n",
    "Other",
  ],
  [
    "a sublist, an empty paragraph and a list of the other kind",
    "- Parent\n  - Kid\n\n  X\n\n  1. Other\n\n  After\n",
    "Kid",
  ],
];
const codeBlock = "  ```\n  neutral\n  ```\n";

for (const [name, markdown, through] of rows) {
  test(`the copy without shapes keeps the lines of an item that holds a block after a container: ${name}`, async () => {
    const engine = await createHeadlessProof();
    const doc = emptied(tight(engine.parseMarkdown(markdown).toJSON() as DocumentJSON));
    const copy = withoutShapes(doc);
    expect(copy.shapes).toContain("block-after-a-container");
    const original = engine.serializeMarkdown(documentFromJSON(engine.schema, doc));
    const written = engine.serializeMarkdown(documentFromJSON(engine.schema, copy.doc));
    const kept = original.slice(0, original.indexOf("\n", original.indexOf(through)) + 1);
    expect(kept, `the original is written ${JSON.stringify(original)}`).toContain(through);
    expect(written.slice(0, kept.length + codeBlock.length)).toBe(kept + codeBlock);
  });
}
