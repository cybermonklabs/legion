import { window } from "./page-window.ts";
import { createProofEditor } from "@legion/proof-editor";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { type BlockSchema, createHeadlessProof } from "@legion/proof-editor/headless";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import { Doc } from "yjs";

export async function createWriter(blockSchema: BlockSchema) {
  const { schema } = await createHeadlessProof({ blockSchema });
  return async (doc: DocumentJSON) => {
    const ydoc = new Doc();
    prosemirrorToYXmlFragment(documentFromJSON(schema, doc), ydoc.getXmlFragment("prosemirror"));
    const root = window.document.createElement("div");
    window.document.body.appendChild(root);
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "writer" },
      ydoc,
      blockSchema,
    });
    try {
      return handle.getMarkdown();
    } finally {
      await handle.destroy();
      root.remove();
      ydoc.destroy();
    }
  };
}
