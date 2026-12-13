/**
 * `@legion/proof-editor/testing`: what a host's tests build schemas, states, views, Yjs documents
 * and the transport's frames and stores with, and the editor's block-level reading of a markdown
 * (`readMarkdownBlocks`), so a host that reaches the editor stack only through this package can
 * still test against it, and the editing entry (`.`) carries none of it. A page never imports it.
 */

export { macBaseKeymap } from "@milkdown/kit/prose/commands";
export { DOMSerializer, type Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
export { EditorState, TextSelection } from "@milkdown/kit/prose/state";
export { EditorView, type NodeView } from "@milkdown/kit/prose/view";
export { prosemirrorJSONToYXmlFragment } from "y-prosemirror";
export { Awareness } from "y-protocols/awareness";
export * as Y from "yjs";
export {
  artifactId,
  authenticatedFrame,
  awarenessFrame,
  closeStores,
  destroySyncs,
  frame,
  paragraphText,
  rowsOf,
  type Scripted,
  savedChanges,
  savedEdit,
  scripted,
  serverWith,
  serverWithHeading,
  stampHeadingId,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  varBytes,
} from "../tests/pending-fixture";
export { type MarkdownBlock, readMarkdownBlocks } from "../tests/markdown-blocks";
