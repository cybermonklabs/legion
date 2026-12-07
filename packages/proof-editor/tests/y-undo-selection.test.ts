/**
 * Where the reader's selection stands through typing and shared Undo, Redo and Undo, held to what
 * the same row gives at `main` (c-selection-cost step 5).
 *
 * On every Yjs transaction y-prosemirror's binding maps the reader's selection to Yjs relative
 * positions (`getRelativeSelection`), and `patches/y-prosemirror@1.3.7.patch` starts that walk at
 * the top-level block that holds each position, given the document the position is in. The undo
 * plugin's own call gives no document and walks from the first block as upstream's does: it also
 * runs in the `apply` of the dispatch a remote or undone change makes (`_typeChanged`), after the
 * binding's mapping holds the new nodes, and the undo stacks keep its answer as the caret a later
 * Undo puts back. So the binding's calls may start at the holding block only where that changes
 * no caret a reader sees, which is what this row compares with `main`.
 *
 * The paragraph holding `Alpha` is the third top-level block, after a paragraph and a list, so a
 * walk that starts at the holding block starts elsewhere than upstream's walk from the first. The
 * first Undo leaves the caret at the start of the paragraph after it, which no key changes, so
 * the Redo runs with the caret past the paragraph it makes longer: there a walk given the old
 * document starts at the caret's own paragraph, while the walk from the first block counts the
 * longer paragraph, and the last Undo puts back the undo plugin's answer.
 */

import { expect, test } from "bun:test";
import type { ResolvedPos } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import { pressKey, typeText } from "./marks-editor";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

/** The paragraph after `Alpha`, which no key changes. */
const LATER = "Omega is the later paragraph, which no key changes.";

const DOCUMENT = [
  "An opening paragraph before the list.",
  "",
  "- First item",
  "- Second item",
  "",
  "Alpha",
  "",
  LATER,
  "",
].join("\n");

const TYPED = " beta gamma";

/** One end of the selection: its absolute position, and the text and offset of its paragraph. */
type End = { offset: number; pos: number; text: string };

/** The selection's anchor and head. */
type Held = { anchor: End; head: End };

/** The selection's anchor and head, each as its absolute position and as its paragraph's text
 *  and its offset there. */
function held(view: EditorView): Held {
  const end = ($pos: ResolvedPos): End => ({
    offset: $pos.parentOffset,
    pos: $pos.pos,
    text: $pos.parent.textContent,
  });
  const { $anchor, $head } = view.state.selection;
  return { anchor: end($anchor), head: end($head) };
}

/** A collapsed selection at `pos`, `offset` into the paragraph whose text is `text`. */
function caret(text: string, offset: number, pos: number): Held {
  return { anchor: { offset, pos, text }, head: { offset, pos, text } };
}

/** The selections this row gave at `main`'s commit 5f38fc74b966fd82f7a4f125c4661574a24e112e,
 *  recorded from a run of this file there on 2026-12-07. The first Undo puts the caret at the
 *  start of the later paragraph rather than after `Alpha`, where the typing started: that is
 *  where `main` places it, and what this row holds. */
const MAIN: Record<string, Held> = {
  before: caret("Alpha", 5, 76),
  typed: caret("Alpha beta gamma", 16, 87),
  undo: caret(LATER, 0, 78),
  redo: caret(LATER, 0, 89),
  undoAgain: caret("Alpha", 5, 76),
};

test("type after Alpha, Undo, Redo, Undo: each selection is the one main gives", async () => {
  await withTwoEditors(
    DOCUMENT,
    ({ alice, sync }) => {
      alice.dom.focus();
      let afterAlpha = -1;
      alice.state.doc.descendants((node, pos) => {
        if (node.isTextblock && node.textContent === "Alpha") afterAlpha = pos + 1 + 5;
      });
      alice.dispatch(
        alice.state.tr.setSelection(TextSelection.create(alice.state.doc, afterAlpha))
      );
      const seen: Record<string, Held> = { before: held(alice) };
      // A character at a time, each relayed as a live room relays it. The characters land well
      // inside the undo manager's capture window, so the typing is one undo step, as a reader's
      // burst of typing is.
      for (const character of TYPED) {
        typeText(alice, character);
        sync();
      }
      expect(
        yUndoPluginKey.getState(alice.state)?.undoManager.undoStack.length,
        "the typing is one undo step"
      ).toBe(1);
      seen.typed = held(alice);
      for (const [step, chord] of [
        ["undo", "Mod-z"],
        ["redo", "Mod-Shift-z"],
        ["undoAgain", "Mod-z"],
      ] as const) {
        pressKey(alice, chord);
        sync();
        seen[step] = held(alice);
      }
      console.log(`y-undo-selection: ${JSON.stringify(seen)}`);
      expect(seen).toEqual(MAIN);
    },
    SHARED_UNDO
  );
});
