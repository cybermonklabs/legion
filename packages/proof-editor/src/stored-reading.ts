import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withoutLeafMarks } from "./editor/schema/leaf-marks.js";
import { withoutRefusedMarks } from "./editor/schema/refused-marks.js";
import { lineFeedText } from "./line-feeds.js";

export function withoutUnstoredMarks(doc: ProseMirrorNode): ProseMirrorNode {
  return withoutLeafMarks(withoutRefusedMarks(doc));
}

export function readAsStored(
  parse: (markdown: string) => ProseMirrorNode,
  markdown: string
): ProseMirrorNode {
  return withoutUnstoredMarks(parse(lineFeedText(markdown).text));
}
