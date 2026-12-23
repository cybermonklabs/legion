import { expect, test } from "bun:test";
import type { ResolvedPos } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { endOfParagraph, SHARED_UNDO, withTwoEditors } from "./two-editors";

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

type End = { offset: number; pos: number; text: string };

type Held = { anchor: End; head: End };

type Step = "before" | "typed" | "undo" | "redo" | "undoAgain";

function held(view: EditorView): Held {
  const end = ($pos: ResolvedPos): End => ({
    offset: $pos.parentOffset,
    pos: $pos.pos,
    text: $pos.parent.textContent,
  });
  const { $anchor, $head } = view.state.selection;
  return { anchor: end($anchor), head: end($head) };
}

function caret(text: string, offset: number, pos: number): Held {
  return { anchor: { offset, pos, text }, head: { offset, pos, text } };
}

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
