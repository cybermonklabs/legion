// Where a comment's mark stands in the browser editor after its anchored paragraph is split,
// joined or deleted (dispatch://INFRA-7439 R3): the mark stays on its own words, or no text holds
// it, and a later edit that types the same words elsewhere brings it back nowhere; an undo of the
// delete puts it back on its words, as an explicit restoration of the mark does. The server reads
// where the mark stands (its anchor refresh), so these rows hold the browser's half of that read.
import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { markedText } from "./mark-text";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { endOfText, placeCaret } from "./paste";

const BY = "alice";
const DOCUMENT = "First words.\n\nAlpha beta gamma.\n\nThird words.\n";
const QUOTE = "beta";

function withEditor(run: (editor: MarksEditor) => void | Promise<void>) {
  return withMarksEditor(DOCUMENT, run);
}

/** Where the top-level block whose text is `text` starts. */
function blockReading(doc: ProseMirrorNode, text: string): number {
  let found = -1;
  doc.forEach((block, pos) => {
    if (block.textContent === text) found = pos;
  });
  if (found < 0) throw new Error(`no top-level block reads ${JSON.stringify(text)}`);
  return found;
}

/** Where `QUOTE` starts in the anchored paragraph `Alpha beta gamma.`. */
function quoteStart(doc: ProseMirrorNode): number {
  return blockReading(doc, "Alpha beta gamma.") + 1 + "Alpha ".length;
}

function commentOnTheQuote(view: EditorView): string {
  const from = quoteStart(view.state.doc);
  return comment(view, QUOTE, BY, "", { from, to: from + QUOTE.length }).id as string;
}

/** The text of each top-level block that holds the mark `id`, with the marked words. */
function blocksHolding(doc: ProseMirrorNode, id: string): [string, string][] {
  const found: [string, string][] = [];
  doc.forEach((block) => {
    const marked = markedText(block, id);
    if (marked !== "") found.push([block.textContent, marked]);
  });
  return found;
}

/** Deletes the anchored paragraph whole, as a reader selects it and presses Backspace. */
function deleteTheAnchoredParagraph(view: EditorView, press: MarksEditor["press"]): void {
  const pos = blockReading(view.state.doc, "Alpha beta gamma.");
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
  press("Backspace");
}

describe("a comment's mark after its paragraph is split, joined or deleted", () => {
  test("a split with Enter before and after the marked words leaves the mark on its words", async () => {
    await withEditor(({ view, press }) => {
      const id = commentOnTheQuote(view);
      placeCaret(view, quoteStart(view.state.doc));
      press("Enter");
      expect(blocksHolding(view.state.doc, id)).toEqual([["beta gamma.", "beta"]]);
      const after = blockReading(view.state.doc, "beta gamma.") + 1 + QUOTE.length;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, after)));
      press("Enter");

      expect(view.state.doc.childCount).toBe(5);
      expect(blocksHolding(view.state.doc, id)).toEqual([["beta", "beta"]]);
    });
  });

  test("a join with Backspace at the start of the anchored paragraph leaves the mark on its words", async () => {
    await withEditor(({ view, press }) => {
      const id = commentOnTheQuote(view);
      placeCaret(view, blockReading(view.state.doc, "Alpha beta gamma.") + 1);
      press("Backspace");

      expect(view.state.doc.childCount).toBe(2);
      expect(blocksHolding(view.state.doc, id)).toEqual([
        ["First words.Alpha beta gamma.", "beta"],
      ]);
    });
  });

  test("a delete of the whole anchored paragraph leaves no text holding the mark", async () => {
    await withEditor(({ view, press }) => {
      const id = commentOnTheQuote(view);
      deleteTheAnchoredParagraph(view, press);

      expect(view.state.doc.textContent).not.toContain("Alpha");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("the quote typed again in another paragraph after the delete takes no mark", async () => {
    await withEditor(({ view, press }) => {
      const id = commentOnTheQuote(view);
      deleteTheAnchoredParagraph(view, press);
      placeCaret(view, endOfText(view.state.doc, "First words."));
      typeText(view, ` ${QUOTE}`);
      placeCaret(view, endOfText(view.state.doc, "Third words."));
      typeText(view, "!");

      expect(view.state.doc.textContent).toContain(`First words. ${QUOTE}`);
      expect(view.state.doc.textContent).toContain("Third words.!");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("undoing the delete puts the mark back on its words", async () => {
    await withEditor(({ view, press }) => {
      const id = commentOnTheQuote(view);
      deleteTheAnchoredParagraph(view, press);
      placeCaret(view, endOfText(view.state.doc, "First words."));
      typeText(view, ` ${QUOTE}`);
      placeCaret(view, endOfText(view.state.doc, "Third words."));
      typeText(view, "!");
      for (let undo = 0; undo < 10 && !view.state.doc.textContent.includes("Alpha"); undo += 1) {
        press("Mod-z");
      }

      expect(view.state.doc.textContent).toContain("Alpha beta gamma.");
      expect(blocksHolding(view.state.doc, id)).toEqual([["Alpha beta gamma.", "beta"]]);
    });
  });
});
