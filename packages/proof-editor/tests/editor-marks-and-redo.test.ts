/**
 * A person's marks and redo key in a live document (INFRA-4848, R4; the editor's rows of the check
 * `c-editor-marks-and-redo`), through `tests/marks-editor.ts`'s editor with the server's block
 * schema, each key through the harness's `press`, which sends it through `handleKeyDown`:
 *
 * - Mod-i and Mod-b over a selection holding a footnote reference mark the text in it alone, never
 *   the reference (`src/typed-leaf-marks.ts`), so the person's editor shows what a second editor
 *   on the same room shows, and what Go's reader and an upload of the same text hold
 *   (`src/editor/schema/leaf-marks.ts`, cybermonklabs/legion#2518).
 * - A comment, a suggestion or an ask, which would mark no text over a selection holding an
 *   inline node that is not text alone, is refused as over an empty selection
 *   (`src/dispatch-action-bar.ts`'s `act`).
 * - Mod-Shift-z redoes the last undo, whichever undo history took it: in `local` mode
 *   prosemirror-history's, or y-prosemirror's undo manager's, which takes Mod-z once
 *   prosemirror-history has nothing left to undo; in `shared` mode (`src/shared-undo.ts`) the undo
 *   manager's first. With nothing left to redo, the redo key changes nothing in either mode
 *   (`src/redo-key.ts`).
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import type { CreateProofEditorOptions, MarkAction } from "../src/lib";
import { RECORD_MARK_TYPES } from "../src/record-mark-retype";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { type MarksEditor, microtasks, texts, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

function inEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> = {}
) {
  return withMarksEditor(markdown, run, { blockSchema, ...options });
}

/** An inline node of a paragraph: its type, its text (a footnote reference's label), and the
 *  names of its marks, sorted. */
interface Inline {
  readonly type: string;
  readonly text: string;
  readonly marks: readonly string[];
}

/** The inline nodes of `doc`'s first paragraph. */
function firstParagraph(doc: ProseMirrorNode): Inline[] {
  const paragraph = doc.firstChild;
  if (paragraph === null || paragraph.type.name !== "paragraph") {
    throw new Error("the document opens with no paragraph");
  }
  const inlines: Inline[] = [];
  paragraph.forEach((node) => {
    inlines.push({
      type: node.type.name,
      text: node.isText ? (node.text ?? "") : String(node.attrs.label ?? ""),
      marks: node.marks.map((mark) => mark.type.name).sort(),
    });
  });
  return inlines;
}

test("Mod-i and Mod-b over a paragraph holding a footnote reference mark its words alone, in the person's editor and in a second editor on the same room", async () => {
  const marked = ["emphasis", "strong"];
  const expected: Inline[] = [
    { type: "text", text: "see the note", marks: marked },
    { type: "footnote_reference", text: "d", marks: [] },
    { type: "text", text: " here", marks: marked },
  ];
  await inEditor("see the note[^d] here\n\n[^d]: The note.", async ({ press, view, ydoc }) => {
    await inEditor(
      "",
      ({ view: second }) => {
        const paragraph = view.state.doc.child(0);
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, 1, 1 + paragraph.content.size)
          )
        );
        press("Mod-i");
        press("Mod-b");
        expect(firstParagraph(view.state.doc), "the person's editor").toEqual(expected);
        expect(firstParagraph(second.state.doc), "a second editor on the same room").toEqual(
          expected
        );
        const room = yXmlFragmentToProseMirrorRootNode(
          ydoc.getXmlFragment("prosemirror"),
          view.state.schema
        );
        expect(room.eq(view.state.doc), "the room reads as the person's editor").toBe(true);
        // Each editor builds a schema of its own, so the two documents compare as JSON.
        expect(second.state.doc.toJSON(), "the second editor reads as the person's").toEqual(
          view.state.doc.toJSON()
        );
      },
      { ydoc }
    );
  });
});

/** The selection bar of `view`'s editor and its three buttons. */
function selectionBar(view: EditorView) {
  const bar = view.dom.parentElement?.querySelector<HTMLElement>(".dispatch-action-bar");
  if (bar === null || bar === undefined) throw new Error("the editor has no selection bar");
  const button = (label: string) => {
    const found = [...bar.querySelectorAll<HTMLButtonElement>("button")].find(
      (candidate) => candidate.textContent === label
    );
    if (found === undefined) throw new Error(`the selection bar has no ${label} button`);
    return found;
  };
  return { ask: button("Ask"), bar, comment: button("Comment"), suggest: button("Suggest") };
}

/** Each record mark of `doc`, as the type of the node holding it and the mark's type. */
function recordMarks(doc: ProseMirrorNode): string[] {
  const marks: string[] = [];
  doc.descendants((node) => {
    for (const mark of node.marks) {
      if (RECORD_MARK_TYPES.has(mark.type.name)) marks.push(`${node.type.name}:${mark.type.name}`);
    }
    return true;
  });
  return marks;
}

test("Comment, Suggest and Ask over a selection holding an image or a footnote reference alone are refused as over an empty selection, and over text beside one they mark the text alone", async () => {
  const actions: MarkAction[] = [];
  await inEditor(
    "The quick ![pic](/p.png) brown[^d] fox\n\n[^d]: The note.",
    ({ handle, view }) => {
      const { ask, bar, comment, suggest } = selectionBar(view);
      const leaves: number[] = [];
      view.state.doc.child(0).forEach((node, offset) => {
        if (!node.isText) leaves.push(1 + offset);
      });
      expect(leaves, "the paragraph's image and footnote reference").toHaveLength(2);
      const select = (from: number, to: number) =>
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
      for (const [from, to] of [...leaves.map((at) => [at, at + 1] as const), [5, 5] as const]) {
        select(from, to);
        expect(bar.style.display, `the bar over ${from}..${to}`).toBe("none");
        for (const button of [comment, suggest, ask]) button.click();
        expect(handle.commentOnSelection(), `commentOnSelection over ${from}..${to}`).toBe(false);
      }
      expect(actions, "nothing reported").toEqual([]);
      expect(recordMarks(view.state.doc), "nothing marked").toEqual([]);

      // "quick " and the image after it.
      select(5, leaves[0] + 1);
      expect(handle.commentOnSelection()).toBe(true);
      expect(actions).toMatchObject([{ kind: "comment", from: 5, to: leaves[0] + 1 }]);
      expect(recordMarks(view.state.doc), "the comment marks the text alone").toEqual([
        "text:proofComment",
      ]);
    },
    { onMarkAction: (action) => void actions.push(action) }
  );
});

test("Mod-Shift-z redoes the last undo, whichever undo history took it: a typed word undone through both histories is back after one Mod-Shift-z, in the editor and in the room", async () => {
  // prosemirror-history takes the undo of the word, and the redo key redoes it there.
  await inEditor("Write to:", ({ press, view }) => {
    placeCaret(view, view.state.doc.child(0).nodeSize - 1);
    typeText(view, " word");
    press("Mod-z");
    expect(texts(view.state.doc), "prosemirror-history's undo").toEqual(["Write to:"]);
    press("Mod-Shift-z");
    expect(texts(view.state.doc), "the redo of prosemirror-history's undo").toEqual([
      "Write to: word",
    ]);
  });
  // Mod-z until the word is gone, through both histories: prosemirror-history's undo takes the
  // word, and once it has nothing left to undo, the undo manager's undo takes the room's last
  // change (that undo) and then the word. A person's keys come further apart than the undo
  // manager's capture timeout (500 ms), so each key's change is an item of its own
  // (`stopCapturing`). Mod-y, Milkdown's other redo key, redoes as Mod-Shift-z does, and so does
  // Mod-Shift-z as key z, the keydown Playwright's ControlOrMeta+Shift+z makes in Chromium.
  for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z as key z", "Mod-y"] as const) {
    await inEditor("Write to:", async ({ depths, press, view, ydoc }) => {
      const undoManager = yUndoPluginKey.getState(view.state)?.undoManager;
      if (undoManager === undefined) throw new Error("the editor holds no undo manager");
      placeCaret(view, view.state.doc.child(0).nodeSize - 1);
      typeText(view, " word");
      undoManager.stopCapturing();
      press("Mod-z");
      expect(texts(view.state.doc), "prosemirror-history's undo").toEqual(["Write to:"]);
      expect(depths().history, "prosemirror-history has nothing left to undo").toBe(0);
      undoManager.stopCapturing();
      press("Mod-z");
      expect(texts(view.state.doc), "the undo manager's undo of that undo").toEqual([
        "Write to: word",
      ]);
      undoManager.stopCapturing();
      press("Mod-z");
      expect(texts(view.state.doc), "the undo manager's undo of the word").toEqual(["Write to:"]);
      press(redoKey);
      expect(texts(view.state.doc), `${redoKey}, the redo of the undo manager's undo`).toEqual([
        "Write to: word",
      ]);
      await microtasks();
      const room = yXmlFragmentToProseMirrorRootNode(
        ydoc.getXmlFragment("prosemirror"),
        view.state.schema
      );
      expect(texts(room), `the room after ${redoKey}`).toEqual(["Write to: word"]);
    });
  }
});

test("The redo key with nothing left to redo changes nothing: after the redo of a typed word's undo, a second and a third press leave the editor and the room as they were", async () => {
  // Mod-Shift-z as key z is the keydown Playwright's ControlOrMeta+Shift+z makes in Chromium:
  // where every command bound under Mod-Shift-z declines it, prosemirror-keymap looks the key up
  // again without its Shift, as Mod-z, whose undo would take the word back out.
  for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z as key z", "Mod-y"] as const) {
    await inEditor("Write to:", async ({ press, redoDepths, view, ydoc }) => {
      placeCaret(view, view.state.doc.child(0).nodeSize - 1);
      typeText(view, " word");
      press("Mod-z");
      expect(texts(view.state.doc), "prosemirror-history's undo").toEqual(["Write to:"]);
      press(redoKey);
      expect(texts(view.state.doc), `the first ${redoKey}, the redo of that undo`).toEqual([
        "Write to: word",
      ]);
      expect(redoDepths(), `nothing left to redo after the first ${redoKey}`).toEqual({
        history: 0,
        yjs: 0,
      });
      await microtasks();
      const room = Y.encodeStateAsUpdate(ydoc);
      for (const nth of ["second", "third"]) {
        press(redoKey);
        expect(texts(view.state.doc), `the editor after the ${nth} ${redoKey}`).toEqual([
          "Write to: word",
        ]);
        await microtasks();
        expect(Y.encodeStateAsUpdate(ydoc), `the room after the ${nth} ${redoKey}`).toEqual(room);
      }
    });
  }
});

test("In shared mode, the redo key with nothing left to redo changes nothing: after shared Undo's redo of a typed word's undo through Yjs, a second and a third press leave the editor and the room as they were", async () => {
  // Shared Undo (`src/shared-undo.ts`) takes the keys from the view's own handleKeyDown, ahead of
  // every keymap, so Mod-z undoes the word through Yjs and the first redo key redoes it there.
  // With nothing left for Yjs to redo, the key must go on to the keymaps' redo commands, and never
  // be looked up again without its Shift, as Mod-z, whose undo would take the word back out.
  for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z as key z", "Mod-y"] as const) {
    await inEditor(
      "Write to:",
      async ({ press, redoDepths, view, ydoc }) => {
        placeCaret(view, view.state.doc.child(0).nodeSize - 1);
        typeText(view, " word");
        press("Mod-z");
        expect(texts(view.state.doc), "shared Undo's undo").toEqual(["Write to:"]);
        expect(redoDepths().yjs, "shared Undo's undo went through Yjs").toBe(1);
        press(redoKey);
        expect(texts(view.state.doc), `the first ${redoKey}, the redo of that undo`).toEqual([
          "Write to: word",
        ]);
        expect(redoDepths(), `nothing left to redo after the first ${redoKey}`).toEqual({
          history: 0,
          yjs: 0,
        });
        await microtasks();
        const roomDoc = yXmlFragmentToProseMirrorRootNode(
          ydoc.getXmlFragment("prosemirror"),
          view.state.schema
        );
        expect(texts(roomDoc), `the room after the first ${redoKey}`).toEqual(["Write to: word"]);
        const room = Y.encodeStateAsUpdate(ydoc);
        for (const nth of ["second", "third"]) {
          press(redoKey);
          expect(texts(view.state.doc), `the editor after the ${nth} ${redoKey}`).toEqual([
            "Write to: word",
          ]);
          await microtasks();
          expect(Y.encodeStateAsUpdate(ydoc), `the room after the ${nth} ${redoKey}`).toEqual(room);
        }
      },
      { undo: "shared" }
    );
  }
});
