import { createProofEditor } from "@legion/proof-editor";
import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { type BlockSchema, createHeadlessProof } from "@legion/proof-editor/headless";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import { Doc } from "yjs";
import { window } from "./page-window.ts";

export async function createWriter(blockSchema: BlockSchema) {
  const { schema } = await createHeadlessProof({ blockSchema });
  const openPage = async () => {
    const ydoc = new Doc();
    const fragment = ydoc.getXmlFragment("prosemirror");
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
    return (doc: DocumentJSON) => {
      ydoc.transact(() => {
        fragment.delete(0, fragment.length);
        prosemirrorToYXmlFragment(documentFromJSON(schema, doc), fragment);
      });
      return handle.getMarkdown();
    };
  };
  let write = await openPage();
  return async (doc: DocumentJSON) => {
    try {
      return write(doc);
    } catch {
      write = await openPage();
    }
    try {
      return write(doc);
    } catch (error) {
      write = await openPage();
      throw error;
    }
  };
}
