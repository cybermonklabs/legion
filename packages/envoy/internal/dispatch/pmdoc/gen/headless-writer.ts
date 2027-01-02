import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { type BlockSchema, createHeadlessProof } from "@legion/proof-editor/headless";

export async function createWriter(blockSchema: BlockSchema) {
  let engine = await createHeadlessProof({ blockSchema });
  return async (doc: DocumentJSON) => {
    try {
      return engine.serializeMarkdown(documentFromJSON(engine.schema, doc));
    } catch (error) {
      engine = await createHeadlessProof({ blockSchema });
      throw error;
    }
  };
}
