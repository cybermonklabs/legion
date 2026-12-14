/**
 * `@legion/proof-editor/testing`: what a host's tests build schemas, states, views, Yjs documents
 * and the transport's frames and stores with, so a host that reaches the editor stack only through
 * this package can still test against it, and the editing entry (`.`) carries none of it. A page
 * never imports it.
 */

export { macBaseKeymap } from "@milkdown/kit/prose/commands";
export { DOMSerializer, type Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
export {
  EditorState,
  NodeSelection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
export { dropPoint } from "@milkdown/kit/prose/transform";
export { DecorationSet, EditorView, type NodeView } from "@milkdown/kit/prose/view";
export { prosemirrorJSONToYXmlFragment, prosemirrorToYXmlFragment } from "y-prosemirror";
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
