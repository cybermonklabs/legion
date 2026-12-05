import type { Mark } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";

/** The marks a person's transaction stored, and where its cursor stood. */
interface Kept {
  marks: readonly Mark[];
  head: number;
}

const keptStoredMarksKey = new PluginKey<Kept | null>("keptStoredMarks");

/**
 * The marks a person's transaction stored for the text typed next, held while plugins append
 * transactions after it.
 *
 * A mark's input rule (`**text**`, `*text*`, `` `text` ``) closes the mark it adds by storing the
 * marks the cursor had before, so the text typed next is not under it. ProseMirror drops stored
 * marks whenever a transaction changes the document without storing marks of its own, and any
 * plugin may append such a transaction to the rule's, such as one that adds a mark to text. The
 * marks the rule stored would then be gone by the next keystroke, and the bold mark, which reaches
 * the character typed at its end, would take the rest of the line: typing
 * `**Status quo is not an excuse.** Reject historical mistakes.` would store the whole sentence
 * bold, and a person who then turned bold off after the space would leave a bold run ending in a
 * space, which the markdown can only write `&#32;**&#82;eject` (dispatch://INFRA-1387, INFRA-4345
 * R6).
 *
 * This plugin remembers the marks a person's own transaction stored, with where its cursor stood,
 * and stores them again after any transaction a plugin appends to it drops them, while the cursor
 * stands there still. A person's next transaction that stores no marks forgets them, as
 * ProseMirror would.
 */
export const keptStoredMarksPlugin = $prose(
  () =>
    new Plugin<Kept | null>({
      key: keptStoredMarksKey,
      state: {
        init: () => null,
        apply(tr, kept) {
          // A transaction a plugin appended, rather than one a person or a peer made.
          if (tr.getMeta("appendedTransaction") !== undefined) {
            return kept === null ? null : { marks: kept.marks, head: tr.mapping.map(kept.head) };
          }
          if (tr.storedMarksSet && tr.storedMarks !== null) {
            return { marks: tr.storedMarks, head: tr.selection.head };
          }
          return null;
        },
      },
      appendTransaction(_transactions, _oldState, newState) {
        const kept = keptStoredMarksKey.getState(newState);
        if (kept === null || kept === undefined || newState.storedMarks !== null) return null;
        if (!newState.selection.empty || newState.selection.head !== kept.head) return null;
        return newState.tr.setStoredMarks(kept.marks).setMeta("addToHistory", false);
      },
    })
);
