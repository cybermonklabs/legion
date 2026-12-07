/**
 * One Undo of a word typed inside a block puts the caret where the typing started, with shared
 * Undo as with local Undo, and with the authored tracker on as with it off.
 *
 * The authored tracker marks each keystroke's text in a transaction it appends to the keystroke's
 * own. y-prosemirror's undo plugin saved on a shared step the caret from before the batch's last
 * transaction, that appended one, which already holds the keystroke, and read it against the Yjs
 * document from before the batch, which does not: one Undo left the caret one character after
 * the place where the typing started. The repository's patch of y-prosemirror has an appended
 * transaction keep the caret its root saved, as prosemirror-history keeps the root's selection
 * (`patches/y-prosemirror@1.3.7.patch` at the root, docs/upstream.md).
 */

import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { pressKey, typeText } from "./marks-editor";
import { withTwoEditors } from "./two-editors";

/** A caret as the reader sees it: the text of its block and its offset there. */
type Caret = [string, number];

function caretOf(view: EditorView): Caret {
  const { $head, empty } = view.state.selection;
  if (!empty) throw new Error("the selection is a range, not a caret");
  return [$head.parent.textContent, $head.parentOffset];
}

/** The position `offset` characters into the one text block of `view` that reads `words`. */
function inBlock(view: EditorView, words: string, offset: number): number {
  const at: number[] = [];
  view.state.doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === words) at.push(pos + 1 + offset);
  });
  if (at.length !== 1) throw new Error(`${at.length} blocks read ${words}`);
  return at[0];
}

/** Whether any text of `view`'s document carries an authorship mark. */
function holdsAuthorship(view: EditorView): boolean {
  let found = false;
  view.state.doc.descendants((node) => {
    if (node.marks.some((mark) => mark.type.name === "proofAuthored")) found = true;
  });
  return found;
}

const LIST = "- Parent\n  - Child\n  - Target\n";

/** Where the word is typed: `offset` characters into the block reading `words`, after `keys`. */
const PLACES = [
  { keys: [], markdown: "Alpha Bravo\n", name: "a paragraph", offset: 9, words: "Alpha Bravo" },
  { keys: [], markdown: LIST, name: "a list item", offset: 3, words: "Target" },
  { keys: ["Tab"], markdown: LIST, name: "a list item just indented", offset: 3, words: "Target" },
] as const;

const SETUPS = [
  { name: "shared Undo with the authored tracker on", proofMarks: true, undo: "shared" },
  { name: "shared Undo with the authored tracker off", proofMarks: false, undo: "shared" },
  { name: "local Undo with the authored tracker on", proofMarks: true, undo: "local" },
  { name: "local Undo with the authored tracker off", proofMarks: false, undo: "local" },
] as const;

for (const place of PLACES) {
  for (const setup of SETUPS) {
    test(`a word typed inside ${place.name}, then one Undo, with ${setup.name}: the caret is back where the typing started`, async () => {
      await withTwoEditors(
        place.markdown,
        ({ alice, sync }) => {
          alice.dom.focus();
          alice.dispatch(
            alice.state.tr.setSelection(
              TextSelection.create(alice.state.doc, inBlock(alice, place.words, place.offset))
            )
          );
          for (const key of place.keys) {
            pressKey(alice, key);
            sync();
          }
          const started = caretOf(alice);
          for (const letter of "Xyz") {
            typeText(alice, letter);
            sync();
          }
          const typed = caretOf(alice);
          expect(typed, "the word was not typed where the caret stood").toEqual([
            `${place.words.slice(0, place.offset)}Xyz${place.words.slice(place.offset)}`,
            place.offset + 3,
          ]);
          expect(holdsAuthorship(alice), "whether the typed word carries authorship").toBe(
            setup.proofMarks
          );
          pressKey(alice, "Mod-z");
          sync();
          expect(caretOf(alice)).toEqual(started);
        },
        { awareness: true, proofMarks: setup.proofMarks, undo: setup.undo }
      );
    });
  }
}
