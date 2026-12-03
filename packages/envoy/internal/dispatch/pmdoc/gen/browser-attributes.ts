import { readFileSync } from "node:fs";
import { join } from "node:path";
import { setBlockIdGenerator } from "@legion/proof-editor";
import { createHeadlessProof, withBlockIds } from "@legion/proof-editor/headless";
import type { Node as ProseMirrorNode } from "prosemirror-model";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";

const command =
  "cd packages/envoy/internal/dispatch/pmdoc/gen && bun browser-attributes.ts > ../testdata/browser-attributes.json";
const blockSchema = JSON.parse(
  readFileSync(join(import.meta.dir, "..", "schema", "blocks.json"), "utf8")
);
const { schema } = await createHeadlessProof({ blockSchema });
const node = (
  name: string,
  attrs: Record<string, unknown> | null,
  children?: ProseMirrorNode[]
) => {
  const type = schema.nodes[name];
  if (!type) throw new Error(`Browser attributes fixture: unknown node type ${name}`);
  return type.createChecked(attrs, children);
};
const suggestion = schema.marks.proofSuggestion;
if (!suggestion) throw new Error("Browser attributes fixture: missing proofSuggestion mark");
const paragraph = (...children: ProseMirrorNode[]) => node("paragraph", null, children);
const tasks = [true, false].map((checked) =>
  node("list_item", { label: "•", listType: "bullet", spread: false, checked }, [
    paragraph(schema.text(checked ? "checked" : "unchecked")),
  ])
);

const fixtures = [
  capture(
    "suggestion",
    paragraph(
      schema.text("suggested text", [
        suggestion.create({
          id: "suggestion-1",
          kind: "insert",
          by: "editor",
          content: "replacement text",
          status: "pending",
          createdAt: "2026-01-01T00:00:00Z",
        }),
      ])
    )
  ),
  capture("task-items", node("bullet_list", { spread: false }, tasks)),
  capture(
    "image-title",
    paragraph(
      node("image", {
        src: "https://example.com/image.png",
        alt: "An example image",
        title: "Image title",
      })
    )
  ),
  capture(
    "table-colwidth",
    node("table", null, [
      node("table_header_row", null, [
        node("table_header", { colwidth: [120] }, [paragraph(schema.text("Header"))]),
      ]),
      node("table_row", null, [
        node("table_cell", { colwidth: [120] }, [paragraph(schema.text("Cell"))]),
      ]),
    ])
  ),
];

function capture(name: string, block: ProseMirrorNode) {
  let blockNumber = 0;
  const mint = () => `b-${String(++blockNumber).padStart(6, "0")}`;
  setBlockIdGenerator(mint);
  const doc = withBlockIds(node("doc", null, [block]), mint);
  const ydoc = new Y.Doc();
  ydoc.clientID = 1;
  prosemirrorToYXmlFragment(doc, ydoc.getXmlFragment("prosemirror"));
  return {
    name,
    yjs_update_v1_b64: Buffer.from(Y.encodeStateAsUpdate(ydoc)).toString("base64"),
    pm_json: doc.toJSON(),
  };
}

console.log(JSON.stringify({ command, fixtures }, null, 2));
