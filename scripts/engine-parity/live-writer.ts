// live-writer.ts - the live editor's writing of each tree input: the serializer a person's browser
// runs, createProofEditor's getMarkdown after setDocumentJSON, built as
// packages/envoy/internal/dispatch/pmdoc/gen/gen.ts builds it: in a happy-dom window, over a
// Y.Doc of its own, with the block schema a browser's editor is built with.
//
//   bun live-writer.ts --root <tree> --in <inputs.jsonl> --out <out.jsonl>
//
// <tree> is a checkout with `bun install` done, whose packages/proof-editor is the editor run.
// Writes one line per input, in input order: {id, source, write: {markdown} | {refusal}} for a
// tree input, and {id, source} for a text input, which it does not write.
import { join } from "node:path";
import { parseArgs } from "node:util";
import { type JSONNode, readBlockSchema } from "./engine.ts";
import { jsonlWriter, records } from "./jsonl.ts";

const { values } = parseArgs({
  options: { root: { type: "string" }, in: { type: "string" }, out: { type: "string" } },
});
if (!values.root || !values.in || !values.out) {
  console.error("usage: bun live-writer.ts --root <tree> --in <inputs.jsonl> --out <out.jsonl>");
  process.exit(2);
}
const editorPackage = join(values.root, "packages/proof-editor");
// The tree's own modules: they are imported from that path at run time, never from this checkout.
const { Window } = await import(Bun.resolveSync("happy-dom", editorPackage));
const Y = await import(Bun.resolveSync("yjs", editorPackage));
const { createProofEditor } = await import(join(editorPackage, "src/lib.ts"));

const domWindow = new Window();
const domDocument = domWindow.document;
Object.assign(globalThis, { document: domDocument, window: domWindow });
const host = domDocument.body.appendChild(domDocument.createElement("div"));
const proof = await createProofEditor(host, {
  blockSchema: readBlockSchema(values.root),
  heatMapMode: "hidden",
  onMarkClick: () => {},
  onMarkHover: () => {},
  user: { color: "#0369a1", name: "alice" },
  ydoc: new Y.Doc(),
});

const out = jsonlWriter(values.out);
for (const input of records<{ id: string; source: string; tree?: JSONNode }>(values.in)) {
  if (input.tree === undefined) {
    out.write({ id: input.id, source: input.source });
    continue;
  }
  try {
    proof.setDocumentJSON(input.tree);
    out.write({ id: input.id, source: input.source, write: { markdown: proof.getMarkdown() } });
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    out.write({ id: input.id, source: input.source, write: { refusal: { message } } });
  }
}
out.close();
await proof.destroy?.();
process.exit(0);
