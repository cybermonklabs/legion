/**
 * A person's redo key redoes the last undo, whichever undo history took it, and with nothing left
 * to redo it changes nothing (INFRA-4848, R4).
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
 * on to prosemirror-history's redo, as before.
 *
 * With nothing left to redo in either history, both redos decline the key, and prosemirror-keymap
 * (1.2.3, `keydownHandler`) then looks a letter key held with Shift up again without its Shift.
 * Chromium reports Playwright's ControlOrMeta+Shift+z as key "z" with Shift held, so that second
 * lookup found Mod-z, and prosemirror-history's undo took back what the last redo gave. So under
 * the history keymap's redo, the key ends in `nothingLeftToRedo`, which takes it and changes
 * nothing. The collab keymap's redo, which the key no longer reaches, is the undo manager's, which
 * has nothing to redo there either: the first command of the key ran it whenever its redo stack
 * held an item. Both of Milkdown's redo keys take the same three commands, so Mod-y redoes, and
 * changes nothing with nothing left to redo, as Mod-Shift-z does.
 *
 * In `shared` mode (`src/shared-undo.ts`), shared Undo takes the redo key first, from the view's
 * own handleKeyDown, and redoes through Yjs. With nothing for it to redo, the key reaches these
 * commands, so with nothing left to redo in prosemirror-history either, `nothingLeftToRedo` takes
 * it there too.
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

/** Takes the redo key and changes nothing: it runs once both histories' redos declined it, with
 *  nothing left to redo, so that prosemirror-keymap never looks the key up again as Mod-z. */
const nothingLeftToRedo: Command = () => true;

/** Above and below the history keymap's priority (Milkdown's default, 50), under the key names
 *  that keymap binds, so that each key runs `redoTheUndoManagersUndo` before prosemirror-history's
 *  redo and `nothingLeftToRedo` after it: Milkdown chains the commands bound under one key name,
 *  highest priority first, and prosemirror-keymap keeps only one of two spellings of the same
 *  key. */
const ABOVE_HISTORY = 100;
const BELOW_HISTORY = 0;

export const redoKey = $shortcut(() => ({
  "Shift-Mod-z": {
    key: "Shift-Mod-z",
    onRun: () => redoTheUndoManagersUndo,
    priority: ABOVE_HISTORY,
  },
  "Shift-Mod-z with nothing left to redo": {
    key: "Shift-Mod-z",
    onRun: () => nothingLeftToRedo,
    priority: BELOW_HISTORY,
  },
  "Mod-y": { key: "Mod-y", onRun: () => redoTheUndoManagersUndo, priority: ABOVE_HISTORY },
  "Mod-y with nothing left to redo": {
    key: "Mod-y",
    onRun: () => nothingLeftToRedo,
    priority: BELOW_HISTORY,
  },
}));
