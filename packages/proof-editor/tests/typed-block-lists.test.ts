/**
 * Lists in the four typed blocks whose `block+` entry the release's manifest creates (a
 * requirement, a check, a plan task, and a reading under a decision or an answered ask): the
 * editor makes them with the input rules, the list commands, Tab and Shift-Tab as it does in a
 * decision, with Undo and Redo of each, and moves focus out where a decision's paragraph does.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { type Item, itemsOf } from "./list-key-carets";
import { type MarksEditor, press, typeText, withMarksEditor } from "./marks-editor";
import { withDomGlobals } from "./paste";

/** Each place a list now stands in, as the block that holds `body`, and that block's id. */
const PLACES = [
  {
    name: "a requirement",
    id: "r-place",
    block: (body: string) => `:::requirement{#r-place}\n${body}\n:::`,
  },
  { name: "a check", id: "c-place", block: (body: string) => `:::check{#c-place}\n${body}\n:::` },
  {
    name: "a plan task",
    id: "t-place",
    block: (body: string) => `:::plan_task{#t-place}\n${body}\n:::`,
  },
  {
    name: "a reading under a decision",
    id: "rd-place",
    block: (body: string) =>
      `::::decision{#d-place}\nThe decision.\n\n:::reading{#rd-place}\n${body}\n:::\n::::`,
  },
  {
    name: "a reading under an answered ask",
    id: "rd-place",
    block: (body: string) =>
      `::::ask{#q-place state="answered" answered_by="alice"}\nWhich one?\n\n- Option A\n- Option B\n\n:::reading{#rd-place}\n${body}\n:::\n::::`,
  },
] as const;

type Place = (typeof PLACES)[number];

/** A document holding `place` around `body`, beside a decision whose paragraph keys are compared
 *  with. */
function documentOf(place: Place, body: string): string {
  return `Before words.\n\n${place.block(body)}\n\n:::decision{#d-compare}\nDecision words.\n:::\n\nAfter words.\n`;
}

function withPlace(
  place: Place,
  body: string,
  run: (editor: MarksEditor) => void | Promise<void>
): Promise<void> {
  return withMarksEditor(documentOf(place, body), run, {
    blockSchema: serverBlockSchema,
    proofMarks: false,
    undo: "shared",
  });
}

/** The block of `doc` whose id is `id`. */
function blockOf(doc: ProseMirrorNode, id: string): ProseMirrorNode {
  let found: ProseMirrorNode | undefined;
  doc.descendants((node) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = node;
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the document holds no block ${id}`);
  return found;
}

/** The shared document's element whose id is `id`, as its children's names. */
function sharedChildren(ydoc: Y.Doc, id: string): string[] {
  const pending: (Y.XmlFragment | Y.XmlElement)[] = [ydoc.getXmlFragment("prosemirror")];
  for (let node = pending.pop(); node !== undefined; node = pending.pop()) {
    for (const child of node.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.getAttribute(BLOCK_ID_ATTR) === id) {
        return child
          .toArray()
          .map((each) => (each instanceof Y.XmlElement ? each.nodeName : "text"));
      }
      pending.push(child);
    }
  }
  throw new Error(`the shared document holds no element ${id}`);
}

/** Puts the caret `offset` into the one text block that reads `words`, and focuses the editor. */
function caretIn(view: EditorView, words: string, offset = 0): void {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at === -1 && node.isTextblock && node.textContent === words) at = pos + 1 + offset;
    return at === -1;
  });
  if (at === -1) throw new Error(`no text block reads ${JSON.stringify(words)}`);
  view.dom.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
}

/** Where the caret stands: the id of the place or decision around it, and whether a list item
 *  holds its text block. */
function caretOf(view: EditorView): { block: unknown; inItem: boolean } {
  const { $head } = view.state.selection;
  let block: unknown;
  for (let depth = $head.depth; depth > 0 && block === undefined; depth--) {
    const id = $head.node(depth).attrs[BLOCK_ID_ATTR];
    if (typeof id === "string" && /-(place|compare)$/.test(id)) block = id;
  }
  return { block, inItem: $head.depth > 1 && $head.node(-1).type.name === "list_item" };
}

/** Counts every update the shared document emits from now on. */
function updatesOf(ydoc: Y.Doc): () => number {
  let count = 0;
  ydoc.on("update", () => {
    count += 1;
  });
  return () => count;
}

/**
 * Takes the change just made back and makes it again, through shared Undo and Redo: each sends an
 * update and keeps the editor focused, and Undo leaves the caret in the place; `made` reads
 * whether the place holds what the change made.
 */
function checkUndoRedo(
  { press: pressChord, view, ydoc }: MarksEditor,
  place: Place,
  made: (block: ProseMirrorNode, shared: string[]) => boolean
): void {
  const holds = () => made(blockOf(view.state.doc, place.id), sharedChildren(ydoc, place.id));
  expect(holds()).toBe(true);
  const updates = updatesOf(ydoc);
  pressChord("Mod-z");
  expect(holds()).toBe(false);
  expect(updates()).toBeGreaterThan(0);
  expect(view.hasFocus()).toBe(true);
  expect(caretOf(view).block).toBe(place.id);
  const afterUndo = updates();
  pressChord("Mod-Shift-z");
  expect(holds()).toBe(true);
  expect(updates()).toBeGreaterThan(afterUndo);
  expect(view.hasFocus()).toBe(true);
}

const LISTS = {
  "- ": "bullet_list",
  "1. ": "ordered_list",
  "- [ ] ": "bullet_list",
} as const;

for (const place of PLACES) {
  for (const [marker, list] of Object.entries(LISTS)) {
    test(`typing ${JSON.stringify(marker)} in ${place.name} makes a list there, and Undo and Redo of it keep focus, caret and the sent update`, async () => {
      await withPlace(place, "Place words.", (editor) => {
        const { view, ydoc } = editor;
        caretIn(view, "Place words.");
        const updates = updatesOf(ydoc);
        for (const character of marker) typeText(view, character);
        const block = blockOf(view.state.doc, place.id);
        expect(block.firstChild?.type.name).toBe(list);
        expect(block.firstChild?.firstChild?.attrs.checked ?? null).toBe(
          marker === "- [ ] " ? false : null
        );
        expect(block.textContent).toBe("Place words.");
        expect(updates()).toBeGreaterThan(0);
        expect(caretOf(view)).toEqual({ block: place.id, inItem: true });
        // `- ` makes the list and `[ ] ` then makes its item a task, each a step of its own.
        const task = marker === "- [ ] ";
        checkUndoRedo(
          editor,
          place,
          (node, shared) =>
            node.firstChild?.type.name === list &&
            shared[0] === list &&
            (!task || node.firstChild?.firstChild?.attrs.checked === false)
        );
      });
    });
  }

  for (const [chord, list] of [
    ["8", "bullet_list"],
    ["7", "ordered_list"],
  ] as const) {
    test(`the Mod-Alt-${chord} list command in ${place.name} makes a ${list} there, and Undo and Redo of it keep focus, caret and the sent update`, async () => {
      await withPlace(place, "Place words.", (editor) => {
        const { view } = editor;
        caretIn(view, "Place words.", 3);
        expect(
          press(view, chord, { altKey: true, ctrlKey: true, keyCode: chord.charCodeAt(0) })
        ).toBe(true);
        expect(blockOf(view.state.doc, place.id).firstChild?.type.name).toBe(list);
        checkUndoRedo(
          editor,
          place,
          (node, shared) => node.firstChild?.type.name === list && shared[0] === list
        );
      });
    });
  }

  test(`Tab on a second item and Shift-Tab on an indented item in ${place.name} move the item, and Undo and Redo of each keep focus, caret and the sent update`, async () => {
    await withPlace(place, "- First\n- Second\n- Third", (editor) => {
      const { press: pressChord, view } = editor;
      const flat: Item[] = [
        ["First", null],
        ["Second", null],
        ["Third", null],
      ];
      const nested: Item[] = [
        ["First", null],
        ["Second", "First"],
        ["Third", null],
      ];
      const items = () => itemsOf(blockOf(view.state.doc, place.id));
      caretIn(view, "Second", 2);
      pressChord("Tab");
      expect(items()).toEqual(nested);
      checkUndoRedo(editor, place, () => items()[1]?.[1] === "First");
      caretIn(view, "Second", 2);
      pressChord("Shift-Tab");
      expect(items()).toEqual(flat);
      checkUndoRedo(editor, place, () => items()[1]?.[1] === null);
    });
  });

  test(`Tab on a first item and Shift-Tab on an outer item in ${place.name} change nothing`, async () => {
    await withPlace(place, "- First\n- Second", ({ press: pressChord, view }) => {
      const before = view.state.doc;
      caretIn(view, "First", 1);
      pressChord("Tab");
      expect(view.state.doc.eq(before)).toBe(true);
      caretIn(view, "Second", 1);
      pressChord("Shift-Tab");
      expect(view.state.doc.eq(before)).toBe(true);
    });
  });

  test(`Tab and Shift-Tab in a paragraph of ${place.name} outside a list move focus as in a decision`, async () => {
    await withPlace(place, "Place words.", ({ view }) => {
      const before = view.state.doc;
      for (const words of ["Place words.", "Decision words."]) {
        for (const shiftKey of [false, true]) {
          caretIn(view, words, 2);
          expect(press(view, "Tab", { keyCode: 9, shiftKey })).toBe(false);
          expect(view.state.doc.eq(before)).toBe(true);
        }
      }
    });
  });

  test(`Control+M then Tab and Control+M then Shift-Tab in a list item of ${place.name} move focus out`, async () => {
    await withPlace(place, "- First\n- Second\n  - Nested", ({ view }) => {
      const before = view.state.doc;
      const keydown = (init: KeyboardEventInit): KeyboardEvent => {
        const event = new window.KeyboardEvent("keydown", {
          bubbles: true,
          cancelable: true,
          ...init,
        });
        withDomGlobals(["KeyboardEvent"], () => view.dom.dispatchEvent(event));
        return event;
      };
      for (const [words, shiftKey] of [
        ["Second", false],
        ["Nested", true],
      ] as const) {
        caretIn(view, words, 1);
        expect(keydown({ ctrlKey: true, key: "m", keyCode: 77 }).defaultPrevented).toBe(true);
        expect(keydown({ key: "Tab", keyCode: 9, shiftKey }).defaultPrevented).toBe(false);
        expect(view.state.doc.eq(before)).toBe(true);
      }
    });
  });
}

test("the ask's options take no indent, while a list in its reading does", async () => {
  const ask = PLACES[4];
  await withPlace(ask, "- Reading one\n- Reading two", ({ press: pressChord, view }) => {
    const before = view.state.doc;
    caretIn(view, "Option B", 1);
    expect(press(view, "Tab", { keyCode: 9 })).toBe(false);
    expect(view.state.doc.eq(before)).toBe(true);
    caretIn(view, "Reading two", 1);
    pressChord("Tab");
    expect(itemsOf(blockOf(view.state.doc, ask.id))).toEqual([
      ["Reading one", null],
      ["Reading two", "Reading one"],
    ]);
  });
});

test('typing "- [ ] " in a decision makes a task there, as in the four types', async () => {
  await withPlace(PLACES[0], "Place words.", ({ view }) => {
    caretIn(view, "Decision words.");
    for (const character of "- [ ] ") typeText(view, character);
    const list = blockOf(view.state.doc, "d-compare").firstChild;
    expect(list?.type.name).toBe("bullet_list");
    expect(list?.firstChild?.attrs.checked).toBe(false);
    expect(list?.textContent).toBe("Decision words.");
  });
});

test('typing "[ ] " at the start of an ask\'s option makes no task of it', async () => {
  const ask = PLACES[4];
  await withPlace(ask, "Reading words.", ({ view }) => {
    caretIn(view, "Option A");
    for (const character of "[ ] ") typeText(view, character);
    const options = blockOf(view.state.doc, "q-place").child(1);
    expect(options.type.name).toBe("bullet_list");
    expect(options.firstChild?.attrs.checked ?? null).toBe(null);
    expect(options.firstChild?.textContent).toBe("[ ] Option A");
  });
});
