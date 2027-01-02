import type { BlockSchema } from "./block-schema.js";
import { BLOCK_ID_NODES } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";
import { type Escapes, ServerWriting } from "./server-writing.js";
import { withNamedBlocks } from "./written-blocks.js";

export interface EngineWriting {
  readonly editor: HeadlessProofEditor;
  readonly topLines: () => number[];
  readonly withEscapes: <Result>(escapes: Escapes, write: () => Result) => Result;
}

export async function createEngineWriting(
  blockSchema: BlockSchema,
  nextId: () => string
): Promise<EngineWriting> {
  const writing = new ServerWriting();
  const editor = await createHeadlessProof({
    blockId: (type) => (BLOCK_ID_NODES.some((name) => name === type.name) ? null : nextId()),
    blockSchema,
    wrapSpec: withNamedBlocks,
    writing: (settings) => writing.settings(settings),
  });
  return {
    editor,
    topLines: () => writing.trace.topLines(),
    withEscapes: (escapes, write) => writing.withEscapes(escapes, write),
  };
}
