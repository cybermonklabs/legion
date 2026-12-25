import type { StoredMark } from "proof-sdk-upstream/src/editor/plugins/marks";
import type { Doc } from "yjs";

export const FRAGMENT_NAME = "prosemirror";
export const MARKS_MAP_NAME = "marks";

export interface RemoteMarksTarget {
  applyRemoteMarks(
    metadata: Record<string, StoredMark>,
    options?: { hydrateAnchors?: boolean }
  ): void;
}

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
