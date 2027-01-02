import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [checkout, writer, input, output] = process.argv.slice(2);
const editor = join(checkout, "packages", "proof-editor");
const { createHeadlessProof } = await import(join(editor, "src", "lib-headless.ts"));
const { documentFromJSON } = await import(join(editor, "src", "document-json.ts"));
const schemaFile = join(checkout, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json");
const blockSchema = JSON.parse(readFileSync(schemaFile, "utf8"));
let minted = 0;
const blockId = () => `b-${String(++minted).padStart(6, "0")}`;
const engine = await createHeadlessProof({ blockSchema, blockId });
const readOnly = await createHeadlessProof({ blockSchema, blockId, readOnly: true });
const read = (markdown: string) => {
  minted = 0;
  return engine.parseMarkdown(markdown).toJSON();
};

let page: ((doc: unknown) => Promise<string>) | undefined;
if (writer === "page") {
  const { Window } = await import(Bun.resolveSync("happy-dom", editor));
  const window = new Window();
  Object.assign(globalThis, { document: window.document, window });
  const { createProofEditor } = await import(join(editor, "src", "lib.ts"));
  const { Doc } = await import(Bun.resolveSync("yjs", editor));
  const { prosemirrorToYXmlFragment } = await import(Bun.resolveSync("y-prosemirror", editor));
  page = async (doc) => {
    const ydoc = new Doc();
    prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
    const root = window.document.createElement("div");
    window.document.body.appendChild(root);
    const handle = await createProofEditor(root, {
      heatMapMode: "hidden", onMarkClick: () => {}, onMarkHover: () => {},
      user: { color: "#0369a1", name: "probe" }, ydoc, blockSchema,
    });
    try {
      return handle.getMarkdown();
    } finally {
      await handle.destroy();
      root.remove();
    }
  };
}

const rows: string[] = [];
for (const line of readFileSync(input, "utf8").split("\n")) {
  if (!line.trim()) continue;
  const row = JSON.parse(line);
  const out: Record<string, unknown> = { id: row.id, md: row.md };
  try {
    minted = 0;
    const doc = row.doc ? documentFromJSON(engine.schema, row.doc) : engine.parseMarkdown(row.md);
    out.pm = doc.toJSON();
    out.w = page ? await page(doc) : engine.serializeMarkdown(doc);
    out.wback = read(out.w as string);
  } catch (error) {
    out.err = String(error).slice(0, 300);
  }
  if (typeof row.md === "string" && !row.doc) {
    minted = 0;
    try {
      out.ro = readOnly.parseMarkdown(row.md).toJSON();
    } catch (error) {
      out.roerr = String(error).slice(0, 300);
    }
  }
  rows.push(`${JSON.stringify(out)}\n`);
}
writeFileSync(output, rows.join(""));
process.exit(0);
