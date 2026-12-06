import { $prose } from "@milkdown/kit/utils";
import { closeHistory, isHistoryTransaction } from "@milkdown/prose/history";
import { keydownHandler } from "@milkdown/prose/keymap";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/prose/state";
import type { EditorView } from "@milkdown/prose/view";
import {
  defaultDeleteFilter,
  defaultProtectedNodes,
  redo,
  undo,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";

function runSharedUndo(state: EditorState, action: "undo" | "redo"): boolean {
  const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(state)?.undoManager;
  const stack = action === "undo" ? manager?.undoStack : manager?.redoStack;
  if (!stack?.length) return false;
  (action === "undo" ? undo : redo)(state);
  return true;
}

// prosemirror-keymap (1.2.3, `keydownHandler`, dist/index.js:103-109) looks a letter key held with
// Shift up again without its Shift when no binding takes it as pressed, and Chromium reports
// Playwright's ControlOrMeta+Shift+z as key "z" with Shift held. So one handler for all three keys
// would undo on a redo key that found nothing to redo. A key held with Shift is looked up in the
// redo bindings alone: with nothing for Yjs to redo, it goes on to the keymaps, where `redoKey`
// (./redo-key.ts) takes it.
const sharedUndoKey = keydownHandler({ "Mod-z": (state) => runSharedUndo(state, "undo") });
const sharedRedoKeys = keydownHandler({
  "Mod-Shift-z": (state) => runSharedUndo(state, "redo"),
  "Mod-y": (state) => runSharedUndo(state, "redo"),
});

export function sharedUndoKeyDown(view: EditorView, event: KeyboardEvent): boolean {
  if (!view.editable) return false;
  return sharedRedoKeys(view, event) || (!event.shiftKey && sharedUndoKey(view, event));
}

export function sharedUndoBeforeInput(view: EditorView, event: InputEvent): boolean {
  if (!view.editable) return false;
  const action =
    event.inputType === "historyUndo" ? "undo" : event.inputType === "historyRedo" ? "redo" : null;
  if (action === null || !runSharedUndo(view.state, action)) return false;
  event.preventDefault();
  return true;
}

const { destroy: destroyUndoListeners } = Object.getPrototypeOf(Y.UndoManager.prototype) as {
  destroy(this: Y.UndoManager): void;
};

export class EditorUndoManager extends Y.UndoManager {
  closeStep(): void {
    super.stopCapturing();
  }

  override stopCapturing(): void {
    // y-prosemirror also calls this for non-history writes such as each heading-id update.
    // They must not split consecutive typing. Keep Yjs's own boundary during undo or redo.
    if (this.undoing || this.redoing) super.stopCapturing();
  }

  override destroy(): void {
    // Reconfiguring plugins replaces the yUndo plugin view, not its state. Clear the departing
    // view's stack listeners without detaching the manager from the document.
    destroyUndoListeners.call(this);
  }

  release(): void {
    super.destroy();
  }
}

export function createEditorUndoManager(fragment: Y.XmlFragment): EditorUndoManager {
  return new EditorUndoManager(fragment, {
    trackedOrigins: new Set([ySyncPluginKey]),
    deleteFilter: (item) => defaultDeleteFilter(item, defaultProtectedNodes),
    captureTransaction: (tr) => tr.meta.get("addToHistory") !== false,
  });
}

/** Close the Yjs typing group without dispatching an editor transaction. */
export function closeSharedUndoStep(view: EditorView): void {
  const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(view.state)?.undoManager;
  if (manager instanceof EditorUndoManager) manager.closeStep();
}

/** Close the typing group in both histories, before or after a discrete editor action. */
export function separateUndoStep(view: EditorView): void {
  view.dispatch(closeHistory(view.state.tr));
  closeSharedUndoStep(view);
}

/** Record the action apart from typing on either side of it in both histories. */
export function dispatchAsOwnUndoStep(view: EditorView, tr: Transaction): void {
  closeSharedUndoStep(view);
  view.dispatch(closeHistory(tr));
  separateUndoStep(view);
}

const batchMarker = new PluginKey("sharedUndoBatch");

// y-prosemirror reads addToHistory from only the last transaction in a batch. An appended
// non-history write (such as stamping a split paragraph's block id) must not hide a local edit.
// A no-step marker makes the batch recordable in Yjs without adding a ProseMirror history step.
export const sharedUndoBatchPlugin = $prose(
  () =>
    new Plugin({
      key: batchMarker,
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
