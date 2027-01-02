import { type DocumentJSON, documentFromJSON } from "@legion/proof-editor/document-json";
import { type BlockSchema, createHeadlessProof } from "@legion/proof-editor/headless";

export async function createWriter(blockSchema: BlockSchema) {
  const { schema, serializeMarkdown } = await createHeadlessProof({ blockSchema });
  return (doc: DocumentJSON) => serializeMarkdown(documentFromJSON(schema, doc));
}
