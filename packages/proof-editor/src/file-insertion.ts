import type { EditorView } from "@milkdown/kit/prose/view";

export interface PendingPicture {
  address: string;
  name: string;
}

export interface EditorInsertHost {
  receiveFiles(files: readonly File[], pictures: readonly PendingPicture[]): void;
}

const insertHosts = new WeakMap<EditorView, EditorInsertHost>();

export function insertHostOf(view: EditorView): EditorInsertHost | undefined {
  return insertHosts.get(view);
}

export function setEditorInsertHost(view: EditorView, host: EditorInsertHost | null): void {
  if (view.isDestroyed || (!view.editable && host !== null)) return;
  if (host) {
    if (insertHosts.get(view) === host) return;
    insertHosts.set(view, host);
  } else if (!insertHosts.delete(view)) {
    return;
  }
  // The host is not document state, but both menu views must redraw immediately.
  view.updateState(view.state);
}

export function takeChosenFiles(_view: EditorView, _files: readonly File[]): void {
  // W5 inserts the pending pictures here before handing the files to the host.
}
