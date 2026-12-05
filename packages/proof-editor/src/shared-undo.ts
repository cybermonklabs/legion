import { closeHistory, isHistoryTransaction } from "@milkdown/kit/prose/history";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import {
  defaultDeleteFilter,
  defaultProtectedNodes,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { readThePage } from "./progressive-build";

const liveUndoManagers = new WeakMap<EditorView, EditorUndoManager>();

function runSharedUndo(view: EditorView, action: "undo" | "redo"): boolean {
  const manager: Y.UndoManager | undefined =
    yUndoPluginKey.getState(view.state)?.undoManager ?? liveUndoManagers.get(view);
  if (!manager) return false;
  manager[action]();
  // A shared editor never falls back to ProseMirror history, even with an empty stack.
  return true;
}

export function sharedUndoKeyDown(view: EditorView, event: KeyboardEvent): boolean {
  if (view.isDestroyed || !view.editable || event.isComposing || view.composing || event.altKey)
    return false;
  // Match Dispatch's platform keys, including browsers with a Mac user agent on another host.
  const mac = navigator.userAgent.includes("Mac");
  const mod = mac ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
  const key = event.key.toLowerCase();
  if (!mod || (key !== "z" && key !== "y") || (key === "y" && event.shiftKey)) return false;
  readThePage(view);
  return runSharedUndo(view, event.shiftKey || key === "y" ? "redo" : "undo");
}

export function sharedUndoBeforeInput(view: EditorView, event: InputEvent): boolean {
  if (view.isDestroyed || !view.editable) return false;
  const action =
    event.inputType === "historyUndo" ? "undo" : event.inputType === "historyRedo" ? "redo" : null;
  if (action === null) return false;
  readThePage(view);
  if (!runSharedUndo(view, action)) return false;
  event.preventDefault();
  return true;
}

const { destroy: destroyUndoListeners } = Object.getPrototypeOf(Y.UndoManager.prototype) as {
  destroy(this: Y.UndoManager): void;
};

export class EditorUndoManager extends Y.UndoManager {
  constructor(
    private readonly view: EditorView,
    fragment: Y.XmlFragment
  ) {
    super(fragment, {
      trackedOrigins: new Set([ySyncPluginKey]),
      deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
      captureTransaction: (tr) => tr.meta.get("addToHistory") !== false,
    });
    // The progressive write path is live before yUndoPlugin can use the complete mapping.
    liveUndoManagers.set(view, this);
  }

  closeStep(): void {
    super.stopCapturing();
  }

  override stopCapturing(): void {
    // y-prosemirror calls this for derived non-history writes, including heading IDs.
    // Those writes must not split consecutive typing. Undo and Redo still need their boundary.
    if (this.undoing || this.redoing) super.stopCapturing();
  }

  override destroy(): void {
    // Plugin reconfiguration replaces the yUndo view, not its state. Remove its old stack
    // listeners without detaching the manager's document observers.
    destroyUndoListeners.call(this);
  }

  release(): void {
    liveUndoManagers.delete(this.view);
    super.destroy();
  }
}

/** Close the Yjs typing group without dispatching an editor transaction. */
function closeSharedUndoStep(view: EditorView): void {
  const manager: Y.UndoManager | undefined =
    yUndoPluginKey.getState(view.state)?.undoManager ?? liveUndoManagers.get(view);
  if (manager instanceof EditorUndoManager) manager.closeStep();
  else manager?.stopCapturing();
}

/** Close both typing groups before or after a discrete editor action. */
export function separateUndoStep(view: EditorView): void {
  if (view.isDestroyed) return;
  view.dispatch(closeHistory(view.state.tr));
  closeSharedUndoStep(view);
}

/** Record the action apart from typing on either side in both histories. */
export function dispatchAsOwnUndoStep(view: EditorView, tr: Transaction): void {
  if (view.isDestroyed || !view.editable) return;
  closeSharedUndoStep(view);
  view.dispatch(closeHistory(tr));
  separateUndoStep(view);
}

const batchMarker = new PluginKey("sharedUndoBatch");

// y-prosemirror reads addToHistory from only the last transaction in a batch. An appended
// non-history write must not hide the local edit that caused it. This no-step marker changes
// Yjs's capture decision without adding a ProseMirror history step.
export const sharedUndoBatchPlugin = $prose(
  () =>
    new Plugin({
      key: batchMarker,
      filterTransaction(tr) {
        // ySync can flush pending derived heading IDs on a selection-only view update.
        // Keep that write out of history without hiding a real edit's final batch marker.
        if (!tr.docChanged && !tr.getMeta(batchMarker)) tr.setMeta("addToHistory", false);
        return true;
      },
      appendTransaction(transactions, _oldState, state) {
        const last = transactions.at(-1);
        if (!last || last.getMeta(batchMarker) || last.getMeta("addToHistory") !== false) return;
        const root = last.getMeta("appendedTransaction") as Transaction | undefined;
        if (
          !root?.docChanged ||
          root.getMeta("addToHistory") === false ||
          root.getMeta(ySyncPluginKey) !== undefined ||
          isHistoryTransaction(root)
        ) {
          return;
        }
        return state.tr.setMeta(batchMarker, true);
      },
    })
);
