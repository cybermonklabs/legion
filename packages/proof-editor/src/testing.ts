/**
 * `@legion/proof-editor/testing`: what a host's tests build schemas, states, views, Yjs documents
 * and the transport's frames and stores with, and the page a host's tool bundles to time the
 * structural carry, so a host that reaches the editor stack only through this package can still
 * test against it, and the editing entry (`.`) carries none of it. A page never imports it.
 */

import { fileURLToPath } from "node:url";

export { macBaseKeymap } from "@milkdown/kit/prose/commands";
export { DOMSerializer, type Node as ProseMirrorNode, Schema } from "@milkdown/kit/prose/model";
export { EditorState, TextSelection } from "@milkdown/kit/prose/state";
export { EditorView, type NodeView } from "@milkdown/kit/prose/view";
export { prosemirrorJSONToYXmlFragment } from "y-prosemirror";
export { Awareness } from "y-protocols/awareness";
export * as Y from "yjs";
export type { CarryTimingPage } from "../tests/carry-timing-page";
export {
  appendParagraph,
  artifactId,
  authenticatedFrame,
  awarenessFrame,
  browserDoc,
  carries,
  changeOf,
  closeStores,
  destroySyncs,
  frame,
  paragraphText,
  rowsOf,
  type Scripted,
  savedChanges,
  savedChangesBy,
  savedEdit,
  savedOldFormChanges,
  scripted,
  serverWith,
  serverWithHeading,
  sortedKeys,
  stampHeadingId,
  statelessFrame,
  storedRow,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  varBytes,
} from "../tests/pending-fixture";

/** The path of the structural carry's timing page, which a tool bundles for a browser. */
export const CARRY_TIMING_PAGE = fileURLToPath(
  new URL("../tests/carry-timing-page.ts", import.meta.url)
);
