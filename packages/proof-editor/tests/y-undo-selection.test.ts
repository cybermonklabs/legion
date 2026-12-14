/**
 * Where the reader's selection stands through typing and shared Undo, Redo and Undo, held to what
 * the same row gives with the walk's fast start turned off.
 *
 * On every Yjs transaction y-prosemirror's binding maps the reader's selection to Yjs relative
 * positions (`getRelativeSelection`), and so does the undo plugin's `apply` for each transaction's
 * old state, whose answer the undo stacks keep as the caret a later Undo or Redo puts back.
 * `patches/y-prosemirror@1.3.7.patch` starts each walk at the top-level block that holds its
 * position, given the document the binding knows its mapping to hold (`_mappedDocNow()`): in the
 * dispatch of a remote or undone change (`_typeChanged`), the document it draws from the mapping's
 * nodes. A walk is given that document through each Yjs transaction that changes nothing, and
 * never again once a Yjs transaction changes something or the binding clears or rewrites the
 * mapping. The mapping's document, not the old state's, is what upstream's walk from the first
 * block counts, so the answers are upstream's (`tests/y-walk-equivalence.test.ts` compares the
 * undo plugin's, the binding's and the cursor plugin's); this row holds the carets a reader sees
 * to the ones upstream's walk gives.
 *
 * The paragraph holding `Alpha` is the third top-level block, after a paragraph and a list, so a
 * walk that starts at the holding block starts elsewhere than upstream's walk from the first. The
 * first Undo puts the caret back after `Alpha`, where the typing started, as the patch's kept caret
 * of a transaction appended to a local edit does; the row then moves it to the start of the
 * paragraph after it, which no key changes, so the Redo runs with the caret past the paragraph it
 * makes longer. In the Redo's dispatch, a walk
 * given the old state's document would start at the caret's own paragraph and the last Undo would
 * put the caret at 78; the walk over the mapping counts the longer paragraph, as upstream's does,
 * and the last Undo puts it back at 76.
 */

import { expect, test } from "bun:test";
import type { ResolvedPos } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { endOfParagraph, SHARED_UNDO, withTwoEditors } from "./two-editors";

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

/** The row's steps, each the point where it reads the selection. */
type Step = "before" | "typed" | "undo" | "redo" | "undoAgain";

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

/** The selections this row gives with the walk's fast start turned off in
 *  `absolutePositionToRelativePosition`, so that every walk goes from the first block as upstream's
 *  does: recorded from a run of this file. The first Undo puts the caret back after `Alpha`, where
 *  the typing started, as the patch's kept caret does. */
const UPSTREAM_WALK: Record<Step, Held> = {
  before: caret("Alpha", 5, 76),
  typed: caret("Alpha beta gamma", 16, 87),
  undo: caret("Alpha", 5, 76),
  redo: caret(LATER, 0, 89),
  undoAgain: caret("Alpha", 5, 76),
};

test("type after Alpha, Undo, a caret moved past it, Redo, Undo: each selection is the one upstream's walk gives", async () => {
  await withTwoEditors(
    DOCUMENT,
    ({ alice, sync }) => {
      alice.dom.focus();
      placeCaret(alice, endOfParagraph(alice.state.doc, 2));
      const seen: Partial<Record<Step, Held>> = { before: held(alice) };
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
        // Before the Redo the caret moves to the start of the later paragraph, past the paragraph
        // the Redo makes longer, which is where a walk given the old state's document goes wrong.
        if (step === "redo") placeCaret(alice, endOfParagraph(alice.state.doc, 2) + 2);
        pressKey(alice, chord);
        sync();
        seen[step] = held(alice);
      }
      console.log(`y-undo-selection: ${JSON.stringify(seen)}`);
      expect(seen).toEqual(UPSTREAM_WALK);
    },
    SHARED_UNDO
  );
});
