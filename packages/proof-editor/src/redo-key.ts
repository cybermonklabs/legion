/**
 * A person's redo key redoes the last undo, whichever undo history took it (INFRA-4848, R4).
 *
 * The live editor keeps two undo histories. prosemirror-history's (Milkdown's `history`) takes
 * Mod-z, Mod-y and Shift-Mod-z first; y-prosemirror's undo manager takes them from the collab
 * plugin's keymap after it, so its undo runs only once prosemirror-history has nothing left to
 * undo, which only that history's undos bring about. An undo of prosemirror-history's that changed
 * the document put its event on that history's redo stack; the undo manager's undo then renders the
 * room over the whole document, and prosemirror-history maps its events through that replacement,
 * which drops every step inside it. So the redo key went to prosemirror-history's redo first, which
 * took an event that changes nothing, and never reached the undo manager's redo.
 *
 * The undo manager's redo stack holds an item only while every change of the room that it tracked
 * since its last undo was one of its own undos and redos: any other change this editor made, a
 * prosemirror-history undo or redo among them, empties it (yjs 13.6.32, `UndoManager`'s
 * `afterTransactionHandler`). So while it holds one, the last undo was the undo manager's, and the
 * redo key redoes it there, ahead of prosemirror-history's redo; while it holds none, the key goes
 * on to prosemirror-history's redo, as before. Both of Milkdown's redo keys take this, so Mod-y
 * redoes as Mod-Shift-z does.
 */

import type { Command } from "@milkdown/kit/prose/state";
import { $shortcut } from "@milkdown/kit/utils";
import { yUndoPluginKey } from "y-prosemirror";

/** The undo manager's redo, where its redo stack holds the last undo; false otherwise, so that
 *  the key goes on to prosemirror-history's redo. */
const redoTheUndoManagersUndo: Command = (state, dispatch) => {
  const undoManager = yUndoPluginKey.getState(state)?.undoManager;
  if (undoManager === undefined || undoManager.redoStack.length === 0) return false;
  return dispatch === undefined || undoManager.redo() !== null;
};

/** Above the history keymap's priority (Milkdown's default, 50), under the key names that keymap
 *  binds, so that each key runs this before prosemirror-history's redo: Milkdown chains the
 *  commands bound under one key name, and prosemirror-keymap keeps only one of two spellings of
 *  the same key. */
const PRIORITY = 100;

export const redoKey = $shortcut(() => ({
  "Shift-Mod-z": { key: "Shift-Mod-z", onRun: () => redoTheUndoManagersUndo, priority: PRIORITY },
  "Mod-y": { key: "Mod-y", onRun: () => redoTheUndoManagersUndo, priority: PRIORITY },
}));
