import type { EditorState, Plugin } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import type * as Y from "yjs";
import type { ProsemirrorMapping } from "./progressive-build";

interface SyncViewObserver {
  beforeSync?(view: EditorView, previous: EditorState): boolean;
  mapped?(view: EditorView, mapping: ProsemirrorMapping, fragment: Y.XmlFragment): void;
}

const observers = new WeakMap<EditorView, Map<object, SyncViewObserver>>();
const wrapped = new WeakSet<Plugin>();

export function notifySyncMapping(
  view: EditorView,
  mapping: ProsemirrorMapping,
  fragment: Y.XmlFragment
): void {
  if (view.isDestroyed) return;
  for (const observer of observers.get(view)?.values() ?? [])
    observer.mapped?.(view, mapping, fragment);
}

export function observeSyncView(
  view: EditorView,
  owner: object,
  observer: SyncViewObserver
): () => void {
  let owned = observers.get(view);
  if (!owned) {
    owned = new Map();
    observers.set(view, owned);
  }
  owned.set(owner, observer);
  wrapSyncView(view);
  return () => {
    if (owned.get(owner) === observer) owned.delete(owner);
    if (owned.size === 0) observers.delete(view);
  };
}

function wrapSyncView(view: EditorView): void {
  const sync = ySyncPluginKey.get(view.state);
  const create = sync?.spec.view;
  if (!sync || !create || wrapped.has(sync)) return;
  wrapped.add(sync);
  sync.spec.view = (editor) => {
    const synced = create(editor);
    const notify = () => {
      const binding = ySyncPluginKey.getState(editor.state)?.binding;
      if (binding?._mappedDocNow() === editor.state.doc) {
        notifySyncMapping(editor, binding.mapping, binding.type);
      }
    };
    notify();
    return {
      ...synced,
      update(updated, previous) {
        for (const observer of observers.get(updated)?.values() ?? []) {
          if (observer.beforeSync?.(updated, previous) === false) return;
        }
        synced.update?.(updated, previous);
        notify();
      },
    };
  };
}
