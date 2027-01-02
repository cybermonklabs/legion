import type { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

const viewStates = new WeakMap<Plugin, PluginKey[]>();

export function syncSkipsViewState(view: EditorView, key: PluginKey): void {
  const sync = ySyncPluginKey.get(view.state);
  const createSyncView = sync?.spec.view;
  if (!sync || !createSyncView) return;
  const held = viewStates.get(sync);
  if (held) {
    if (!held.includes(key)) held.push(key);
    return;
  }
  const keys = [key];
  viewStates.set(sync, keys);
  sync.spec.view = (editor) => {
    const synced = createSyncView(editor);
    return {
      ...synced,
      update(updated, previous) {
        if (
          updated.state.doc === previous.doc &&
          keys.some((each) => each.getState(updated.state) !== each.getState(previous))
        )
          return;
        synced.update?.(updated, previous);
      },
    };
  };
}
