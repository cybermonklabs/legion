import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import * as Y from "yjs";
import type { CreateProofEditorOptions, MarkAction } from "../src/lib";
import { RECORD_MARK_TYPES } from "../src/record-mark-retype";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { type MarksEditor, microtasks, texts, typeKeys, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

function inEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  options: Partial<CreateProofEditorOptions> = {}
) {
  return withMarksEditor(markdown, run, { blockSchema, ...options });
}

interface Inline {
  readonly type: string;
  readonly text: string;
  readonly marks: readonly string[];
}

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
        expect(second.state.doc.toJSON(), "the second editor reads as the person's").toEqual(
          view.state.doc.toJSON()
        );
      },
      { ydoc }
    );
  });
});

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

test("Mod-Shift-z redoes the last undo, whichever undo history took it: a typed word undone by prosemirror-history in local mode, and by the undo manager in shared mode, is back after one press of a redo key, in the editor and in the room", async () => {
  await inEditor("Write to:", ({ press, view }) => {
    placeCaret(view, view.state.doc.child(0).nodeSize - 1);
    typeKeys(view, " word");
    press("Mod-z");
    expect(texts(view.state.doc), "prosemirror-history's undo").toEqual(["Write to:"]);
    press("Mod-Shift-z");
    expect(texts(view.state.doc), "the redo of prosemirror-history's undo").toEqual([
      "Write to: word",
    ]);
  });
  for (const undo of ["local", "shared"] as const) {
    for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z with Caps Lock", "Mod-y"] as const) {
      await inEditor(
        "Write to:",
        async ({ press, redoDepths, view, ydoc }) => {
          placeCaret(view, view.state.doc.child(0).nodeSize - 1);
          typeKeys(view, " word");
          press("Mod-z");
          expect(texts(view.state.doc), `the ${undo} mode's undo of the word`).toEqual([
            "Write to:",
          ]);
          expect(redoDepths(), `the history that took the ${undo} mode's undo`).toEqual(
            undo === "local" ? { history: 1, yjs: 0 } : { history: 0, yjs: 1 }
          );
          press(redoKey);
          expect(texts(view.state.doc), `${redoKey}, the redo of the ${undo} mode's undo`).toEqual([
            "Write to: word",
          ]);
          await microtasks();
          const room = yXmlFragmentToProseMirrorRootNode(
            ydoc.getXmlFragment("prosemirror"),
            view.state.schema
          );
          expect(texts(room), `the room after ${redoKey} in ${undo} mode`).toEqual([
            "Write to: word",
          ]);
        },
        { undo }
      );
    }
  }
});

test("The redo key with nothing left to redo changes nothing: after the redo of a typed word's undo, a second and a third press leave the editor and the room as they were", async () => {
  for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z with Caps Lock", "Mod-y"] as const) {
    await inEditor("Write to:", async ({ press, redoDepths, view, ydoc }) => {
      placeCaret(view, view.state.doc.child(0).nodeSize - 1);
      typeKeys(view, " word");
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
  for (const redoKey of ["Mod-Shift-z", "Mod-Shift-z with Caps Lock", "Mod-y"] as const) {
    await inEditor(
      "Write to:",
      async ({ press, redoDepths, view, ydoc }) => {
        placeCaret(view, view.state.doc.child(0).nodeSize - 1);
        typeKeys(view, " word");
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
