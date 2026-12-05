import { expect, test } from "bun:test";
import { withMarksEditor } from "./marks-editor";

const SENTENCE = "The quick brown fox";

// With local undo, Undo and Redo are ProseMirror history's alone. Each Redo key redoes, and,
// pressed again with nothing left to redo, changes nothing: prosemirror-keymap reads a declined
// Mod-Shift-z whose key is "z", as Caps Lock makes it, again as Mod-z, which would take the edit
// back, and the next press would redo it again.
test("with local undo, each Redo key redoes the edit Mod-z took back, and pressed again leaves it in", async () => {
  await withMarksEditor(
    SENTENCE,
    ({ press, view }) => {
      view.dispatch(view.state.tr.insertText("!", 20, 20));
      for (const chord of ["Mod-Shift-z with Caps Lock", "Mod-Shift-z", "Mod-y"] as const) {
        press("Mod-z");
        expect(view.state.doc.textContent, `Mod-z before ${chord}`).toBe(SENTENCE);
        press(chord);
        expect(view.state.doc.textContent, `${chord} did not redo`).toBe(`${SENTENCE}!`);
        press(chord);
        expect(view.state.doc.textContent, `${chord} with nothing to redo`).toBe(`${SENTENCE}!`);
      }
    },
    { undo: "local" }
  );
});
