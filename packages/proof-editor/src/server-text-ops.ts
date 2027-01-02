import type {
  DocumentJSON,
  ReadPiecesAnswer,
  ReadPiecesRequest,
  WriteRunsAnswer,
  WriteRunsRequest,
} from "@legion/contracts/dispatch-editor-text";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { documentFromJSON } from "./document-json.js";
import type { ServerText } from "./server-text.js";

export function serverTextOps(text: ServerText) {
  const blockOf = (block: DocumentJSON) => documentFromJSON(text.editor.schema, block);
  return {
    "read-pieces": ({ pieces }: ReadPiecesRequest): ReadPiecesAnswer<ProseMirrorNode> => ({
      readings: text.readPieces(pieces),
    }),
    "write-runs": ({ runs }: WriteRunsRequest): WriteRunsAnswer<ProseMirrorNode> => ({
      writings: text.writeRuns(
        runs.map(({ blocks, before, ...run }) => ({
          ...run,
          blocks: blocks.map(blockOf),
          before: before?.map(blockOf),
        }))
      ),
    }),
  };
}
