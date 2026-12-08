/**
 * `@legion/proof-editor/roots`: the two roots a Dispatch document holds, named as the server names
 * them (packages/envoy/internal/dispatch/docs/tree.go), and the projection of its margin records
 * into an editor. A rename on one side alone would leave the browser reading an empty root.
 *
 * They are an entry of their own, which loads no library at all, because a host names them outside
 * its two lazy chunks: the document transport (`./transport`) and the editor (`.`) each carry the
 * collaboration stack, and a host page that imported a root's name or `bindRemoteMarks` from
 * either would load that chunk with its first paint, or, under a bundler that drops what a page
 * does not use, would still load it in every runtime that does not (a dev server, a test runner).
 */

import type { StoredMark } from "proof-sdk-upstream/src/editor/plugins/marks";
import type { Doc } from "yjs";

/** The editor's tree. */
export const FRAGMENT_NAME = "prosemirror";
/** The margin records the server projects. */
export const MARKS_MAP_NAME = "marks";

/** What `bindRemoteMarks` projects the margin records into: an editor's handle (`.`). */
export interface RemoteMarksTarget {
  applyRemoteMarks(
    metadata: Record<string, StoredMark>,
    options?: { hydrateAnchors?: boolean }
  ): void;
}

/**
 * Projects the document's `marks` map into the editor now and after every transaction that changes
 * it, and returns the unbinding. The projection waits for the end of the transaction: Yjs calls
 * the map's observers before the deep observer through which y-prosemirror draws the same
 * transaction's text, so projecting from the map's observer sees the text before the update and
 * writes it back (a remote accept of a suggestion, arriving with its projection, reverts). The
 * observer only notes that the map changed.
 */
export function bindRemoteMarks(doc: Doc, handle: RemoteMarksTarget): () => void {
  const marks = doc.getMap(MARKS_MAP_NAME);
  const project = () => {
    handle.applyRemoteMarks(marks.toJSON() as Record<string, StoredMark>, {
      hydrateAnchors: false,
    });
  };
  let changed = false;
  const noteChange = () => {
    changed = true;
  };
  const projectChange = () => {
    if (changed) {
      changed = false;
      project();
    }
  };
  project();
  marks.observe(noteChange);
  doc.on("afterTransaction", projectChange);
  return () => {
    marks.unobserve(noteChange);
    doc.off("afterTransaction", projectChange);
  };
}
