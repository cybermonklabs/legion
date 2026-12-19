/**
 * `@legion/proof-editor/display`: collab-free, editor-free entry point for drawing a shown
 * document (the server's display tree, its marks, block hosts, highlights and change decorations)
 * without constructing an `Editor` or `EditorView` and without loading any collaboration library.
 */

export {
  type Attrs,
  type DOMOutputSpec,
  DOMSerializer,
  type Fragment,
  type Mark,
  type MarkType,
  type Node as ProseMirrorNode,
  type NodeType,
  Schema,
} from "@milkdown/kit/prose/model";
export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockSchema,
  BlockTypeSchema,
  HostBlockRenderer,
} from "./block-schema";
export { drawCellLineWidths } from "./cell-line-widths";
export {
  type BlockMark,
  type BlockWidget,
  type ChangeDecorations,
  type DrawDisplayTreeOptions,
  drawDisplayTree,
  findBlockHost,
  type RenderSpecWithAttrs,
  type TextDecoration,
} from "./display-decorations";
export { type DocumentJSON, type DocumentMarkJSON, documentFromJSON } from "./document-json";
export { type DocumentReading, type ParagraphReading, readDocument } from "./document-reading";
export {
  BLOCK_ID_ATTR,
  BLOCK_ID_DOM_ATTR,
  blockIdOf,
  isIdentifiedBlock,
} from "./editor/schema/block-ids";
export { linkedImageAnchor } from "./editor/schema/linked-image";
export type { RawHtml, SoftBreaks } from "./markdown-policies";
export {
  createDisplaySchema,
  DISPLAY_HIGHLIGHT_MARK,
  type DisplaySchemaOptions,
} from "./proof-schema";
export { type QuoteAnchor, quoteAnchor } from "./quote-anchor";
export type {
  EditorReferences,
  OfferedReference,
  ReferenceCandidate,
  ReferenceTarget,
} from "./reference-decorations";
export { isTaskFormCommentParagraph } from "./task-form-comment";
