/**
 * A block holding a content shape the manifest reads and does not create, a requirement whose
 * content is a list, in an editor of that manifest: a person edits it as any other block, and
 * every edit, with its Undo and Redo, reaches the shared document. The widened content comes
 * from the widened shape's writer (`widenedYDoc`), since the test's manifest creates none of it.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { moveOutlineRange } from "../src/outliner-structure";
import { endOfTask } from "../src/progressive-build";
import { dispatchAsOwnUndoStep } from "../src/shared-undo";
import { corpusFile, readerBlockSchema, widenedYDoc } from "./content-shapes-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { DOM_GLOBALS, pasteClipboard, withDomGlobals } from "./paste";
import { BLOCKS, paragraph, paragraphs } from "./progressive-build-fixture";

/** The corpus's requirement whose content is a list, and the word only its last item holds. */
const WIDENED = corpusFile("requirement", "list-only");
const WIDENED_ID = "r-list-only";
const LATE = "late-requirement-2";

/** The block of `doc` whose id is `id`, with its position. */
function blockWithId(doc: ProseMirrorNode, id: string): { node: ProseMirrorNode; pos: number } {
  let found: { node: ProseMirrorNode; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = { node, pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`the editor holds no block ${id}`);
  return found;
}

function selectBlock(view: EditorView, id: string): void {
  const { pos } = blockWithId(view.state.doc, id);
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

/** Where the widened requirement stands among the top-level blocks of the editor's document and of
 *  the shared one, each as its index, or -1 where the document holds no block with its last word,
 *  so a block of the editor's that the shared document lacks shows. */
function widenedAt({ view, ydoc }: MarksEditor): { editor: number; shared: number } {
  const editor: ProseMirrorNode[] = [];
  view.state.doc.forEach((node) => {
    editor.push(node);
  });
  const shared = ydoc.getXmlFragment("prosemirror").toArray();
  return {
    editor: editor.findIndex(
      (node) =>
        node.attrs[BLOCK_ID_ATTR] === WIDENED_ID &&
        node.firstChild?.type.name === "bullet_list" &&
        node.textContent.includes(LATE)
    ),
    shared: shared.findIndex(
      (element) =>
        element instanceof Y.XmlElement &&
        element.getAttribute(BLOCK_ID_ATTR) === WIDENED_ID &&
        element.toString().includes(LATE)
    ),
  };
}

/** Whether the editor's document and the shared one hold `words`. */
function holding({ view, ydoc }: MarksEditor, words: string): { editor: boolean; shared: boolean } {
  return {
    editor: view.state.doc.textContent.includes(words),
    shared: ydoc.getXmlFragment("prosemirror").toString().includes(words),
  };
}

/** A cut as the browser delivers it to the editor, and the clipboard it wrote. */
function cut(view: EditorView): { html: string; text: string } {
  const clipboardData = new window.DataTransfer();
  const event = new window.ClipboardEvent("cut", {
    bubbles: true,
    cancelable: true,
    clipboardData,
  });
  withDomGlobals(DOM_GLOBALS, () => view.dom.dispatchEvent(event));
  return { html: clipboardData.getData("text/html"), text: clipboardData.getData("text/plain") };
}

test("a person deletes, moves, cuts and pastes a whole widened block, and Undo and Redo of each go through", async () => {
  await withMarksEditor(
    await widenedYDoc(`Before words.\n\n${WIDENED.markdown}\nAfter words.\n`),
    (editor) => {
      const { press, view } = editor;
      const absent = { editor: -1, shared: -1 };
      const inPlace = { editor: 1, shared: 1 };
      expect(widenedAt(editor)).toEqual(inPlace);

      // The delete of the selected block.
      selectBlock(view, WIDENED_ID);
      press("Backspace");
      expect(widenedAt(editor)).toEqual(absent);
      press("Mod-z");
      expect(widenedAt(editor)).toEqual(inPlace);
      press("Mod-Shift-z");
      expect(widenedAt(editor)).toEqual(absent);
      press("Mod-z");
      expect(widenedAt(editor)).toEqual(inPlace);

      // The outline's move of the block below the last paragraph, as the handle's drag makes it.
      const { node, pos } = blockWithId(view.state.doc, WIDENED_ID);
      const tr = view.state.tr;
      expect(moveOutlineRange(tr, pos, pos + node.nodeSize, view.state.doc.content.size)).toBe(
        true
      );
      dispatchAsOwnUndoStep(view, tr);
      const moved = { editor: 2, shared: 2 };
      expect(widenedAt(editor)).toEqual(moved);
      press("Mod-z");
      expect(widenedAt(editor)).toEqual(inPlace);
      press("Mod-Shift-z");
      expect(widenedAt(editor)).toEqual(moved);
      press("Mod-z");
      expect(widenedAt(editor)).toEqual(inPlace);

      // The cut of the selected block.
      selectBlock(view, WIDENED_ID);
      const clipboard = cut(view);
      expect(clipboard.text).toContain(LATE);
      expect(widenedAt(editor)).toEqual(absent);
      press("Mod-z");
      expect(widenedAt(editor)).toEqual(inPlace);
      press("Mod-Shift-z");
      expect(widenedAt(editor)).toEqual(absent);

      // The paste of the cut block after the last paragraph: its words come back, wherever the
      // editor's manifest lets the list stand.
      const end = view.state.doc.content.size - 1;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, end)));
      withDomGlobals(DOM_GLOBALS, () => pasteClipboard(view, clipboard));
      const pasted = { editor: true, shared: true };
      const gone = { editor: false, shared: false };
      expect(holding(editor, LATE)).toEqual(pasted);
      press("Mod-z");
      expect(holding(editor, LATE)).toEqual(gone);
      press("Mod-Shift-z");
      expect(holding(editor, LATE)).toEqual(pasted);
    },
    { blockSchema: readerBlockSchema, undo: "shared" }
  );
});

/** The requirement the page inserts, its words, and the words of the list another writer puts
 *  in it. */
const PAGE_REQUIREMENT = "r-page";
const PAGE_WORDS = "The page's own requirement.";
const LISTED = "A listed line of another writer.";

/** Puts, as another writer does, a one-item list at the end of the requirement `id` of `page`. */
function anotherWritersList(page: Y.Doc, id: string): void {
  const other = new Y.Doc();
  try {
    Y.applyUpdate(other, Y.encodeStateAsUpdate(page));
    const before = Y.encodeStateVector(other);
    other.transact(() => {
      const requirement = other
        .getXmlFragment("prosemirror")
        .toArray()
        .find(
          (child): child is Y.XmlElement =>
            child instanceof Y.XmlElement && child.getAttribute(BLOCK_ID_ATTR) === id
        );
      if (requirement === undefined) throw new Error(`the shared document holds no block ${id}`);
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText(LISTED)]);
      const item = new Y.XmlElement("list_item");
      item.insert(0, [paragraph]);
      const list = new Y.XmlElement("bullet_list");
      list.insert(0, [item]);
      requirement.insert(requirement.length, [list]);
    });
    Y.applyUpdate(page, Y.encodeStateAsUpdate(other, before));
  } finally {
    other.destroy();
  }
}

function childNames(node: ProseMirrorNode | Y.XmlElement): string[] {
  if (node instanceof Y.XmlElement) {
    return node
      .toArray()
      .map((child) => (child instanceof Y.XmlElement ? child.nodeName : "#text"));
  }
  const names: string[] = [];
  node.forEach((child) => {
    names.push(child.type.name);
  });
  return names;
}

test("another writer's list put in the page's requirement while the build is held reaches the editor inside the requirement, as the Y.Doc holds it", async () => {
  const ydoc = await widenedYDoc(paragraphs(BLOCKS));
  let building: EditorView | undefined;
  let held = false;
  await withMarksEditor(
    ydoc,
    ({ view }) => {
      expect(held).toBe(true);
      const drawn = blockWithId(view.state.doc, PAGE_REQUIREMENT).node;
      expect(childNames(drawn)).toEqual(["paragraph", "bullet_list"]);
      expect(drawn.textContent).toBe(`${PAGE_WORDS}${LISTED}`);
      expect(view.state.doc.child(1).textContent).toBe(paragraph(0));
    },
    {
      blockSchema: readerBlockSchema,
      undo: "local",
      beforeBuild(view) {
        building = view;
      },
      async betweenBatches(done) {
        await endOfTask();
        if (done !== 1) return;
        if (building === undefined) throw new Error("the build never handed over its view");
        const view = building;
        expect(view.state.doc.childCount).toBeLessThan(BLOCKS);
        expect(yUndoPluginKey.getState(view.state)).toBeUndefined();
        const { schema } = view.state;
        const requirement = schema.nodes.requirement.create(
          { [BLOCK_ID_ATTR]: PAGE_REQUIREMENT },
          schema.nodes.paragraph.create(null, schema.text(PAGE_WORDS))
        );
        dispatchAsOwnUndoStep(view, view.state.tr.insert(0, requirement));
        anotherWritersList(ydoc, PAGE_REQUIREMENT);
        const shared = ydoc.getXmlFragment("prosemirror").get(0);
        if (!(shared instanceof Y.XmlElement))
          throw new Error("the shared first block is no element");
        expect(childNames(shared)).toEqual(["paragraph", "bullet_list"]);

        const drawn = view.state.doc.child(0);
        expect(drawn.attrs[BLOCK_ID_ATTR]).toBe(PAGE_REQUIREMENT);
        expect(childNames(drawn)).toEqual(childNames(shared));
        expect(drawn.textContent).toBe(`${PAGE_WORDS}${LISTED}`);
        expect(view.state.doc.child(1).textContent).toBe(paragraph(0));
        held = true;
      },
    }
  );
});
