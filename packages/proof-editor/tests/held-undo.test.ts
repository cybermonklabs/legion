/**
 * An Undo or Redo never removes a block holding a content shape the page may not create, even
 * one that came to hold it after the page's own edit: a requirement the page inserted, into which
 * another writer then put a list, would go with that list once an Undo of the insertion deleted
 * it. Shared Undo and Redo try each item on a copy of the document first (`EditorUndoManager`'s
 * trial), and the editor's filter judges local history's Undo as every local transaction
 * (`declinesWidenedBlockEdit`); both answer through `losesHeldBlock`.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { heldBlockIds } from "../src/held-blocks";
import type { EditDeclined } from "../src/lib";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { moveOutlineRange } from "../src/outliner-structure";
import { endOfTask } from "../src/progressive-build";
import { dispatchAsOwnUndoStep } from "../src/shared-undo";
import { corpusFile, readerBlockSchema, widenedYDoc } from "./content-shapes-fixture";
import { type MarksEditor, pressKey, typeText, withMarksEditor } from "./marks-editor";
import { DOM_GLOBALS, drag, withDomGlobals } from "./paste";
import { BLOCKS, paragraph, paragraphs } from "./progressive-build-fixture";

/** The corpus's requirement holding a paragraph and then a list: a held block. */
const HELD = corpusFile("requirement", "paragraph-then-list");
const HELD_ID = "r-paragraph-then-list";

const PLAIN = "Before words.\n\nAfter words.\n";
const WITH_HELD = `Before words.\n\n${HELD.markdown}\nAfter words.\n`;
const WITH_PLAIN_REQUIREMENT = [
  "Before words.",
  "",
  ":::requirement{#r-plain}",
  "A paragraph-only requirement.",
  ":::",
  "",
  "After words.",
  "",
].join("\n");

/** The requirement the page inserts, and its words. */
const PAGE_REQUIREMENT = "r-page";
const PAGE_WORDS = "The page's own requirement.";

/** The words of the list another writer puts in a requirement. */
const LISTED = "A listed line of another writer.";

interface Page extends MarksEditor {
  /** Each declined edit the editor reported, in order. */
  readonly declined: EditDeclined[];
}

/** Runs `run` against an editor of the release's manifest, with shared Undo unless `options`
 *  says otherwise, over a shared document a writer of the widened shape stored from `seed`, or
 *  over the document `seed`. */
async function withPage(
  seed: string | Y.Doc,
  run: (page: Page) => void | Promise<void>,
  options: Parameters<typeof withMarksEditor>[2] = {}
): Promise<void> {
  const declined: EditDeclined[] = [];
  await withMarksEditor(
    typeof seed === "string" ? await widenedYDoc(seed) : seed,
    (editor) => run({ ...editor, declined }),
    {
      blockSchema: readerBlockSchema,
      onEditDeclined: (edit) => declined.push(edit),
      undo: "shared",
      ...options,
    }
  );
}

const ANOTHER_WRITER = Symbol("another writer");

/** Makes `change` as another writer does: on a Y.Doc of its own holding everything `page` holds,
 *  whose update then reaches `page`. */
function anotherWriter(page: Y.Doc, change: (fragment: Y.XmlFragment) => void): void {
  const other = new Y.Doc();
  try {
    Y.applyUpdate(other, Y.encodeStateAsUpdate(page));
    const before = Y.encodeStateVector(other);
    other.transact(() => change(other.getXmlFragment("prosemirror")));
    Y.applyUpdate(page, Y.encodeStateAsUpdate(other, before), ANOTHER_WRITER);
  } finally {
    other.destroy();
  }
}

function findElement(parent: Y.XmlFragment | Y.XmlElement, id: string): Y.XmlElement | undefined {
  for (const child of parent.toArray()) {
    if (!(child instanceof Y.XmlElement)) continue;
    if (child.getAttribute(BLOCK_ID_ATTR) === id) return child;
    const found = findElement(child, id);
    if (found !== undefined) return found;
  }
  return undefined;
}

/** The element of `fragment`, at any depth, whose block id is `id`. */
function elementWithId(fragment: Y.XmlFragment, id: string): Y.XmlElement {
  const element = findElement(fragment, id);
  if (element === undefined) throw new Error(`the shared document holds no block ${id}`);
  return element;
}

/** Puts a one-item list at the end of the block of `fragment` whose id is `id`. */
function addList(fragment: Y.XmlFragment, id: string): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.setAttribute(BLOCK_ID_ATTR, "p-listed");
  paragraph.insert(0, [new Y.XmlText(LISTED)]);
  const item = new Y.XmlElement("list_item");
  item.setAttribute(BLOCK_ID_ATTR, "i-listed");
  item.insert(0, [paragraph]);
  const list = new Y.XmlElement("bullet_list");
  list.setAttribute(BLOCK_ID_ATTR, "l-listed");
  list.insert(0, [item]);
  const requirement = elementWithId(fragment, id);
  requirement.insert(requirement.length, [list]);
}

/** The words of `node`'s shared text, without the marks the editor writes around them. */
function yWords(node: Y.XmlFragment | Y.XmlElement | Y.XmlText): string {
  return node instanceof Y.XmlText
    ? (node.toDelta() as { insert: unknown }[])
        .map(({ insert }) => (typeof insert === "string" ? insert : ""))
        .join("")
    : node
        .toArray()
        .map((child) => yWords(child as Y.XmlElement | Y.XmlText))
        .join(" ");
}

/** The words of the shared block whose id is `id`, or undefined where the document holds none. */
function sharedBlockWords(ydoc: Y.Doc, id: string): string | undefined {
  const element = findElement(ydoc.getXmlFragment("prosemirror"), id);
  return element === undefined ? undefined : yWords(element);
}

/** The block of `doc` whose id is `id`, with its position, or undefined. */
function blockWithId(
  doc: ProseMirrorNode,
  id: string
): { node: ProseMirrorNode; pos: number } | undefined {
  let found: { node: ProseMirrorNode; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = { node, pos };
    return found === undefined;
  });
  return found;
}

function editorBlockWords(view: EditorView, id: string): string | undefined {
  return blockWithId(view.state.doc, id)?.node.textContent;
}

/** The position of the start of the text block whose text starts with `text`. */
function textStart(doc: ProseMirrorNode, text: string): number {
  let at = -1;
  doc.descendants((node, pos) => {
    if (at === -1 && node.isTextblock && node.textContent.startsWith(text)) at = pos + 1;
    return at === -1;
  });
  if (at === -1) throw new Error(`no text block reads ${JSON.stringify(text)}`);
  return at;
}

function caretAt(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/** The page inserts a paragraph-only requirement at `at`, as a step of its own. */
function insertRequirement(view: EditorView, at: number): void {
  const { schema } = view.state;
  const requirement = schema.nodes.requirement.create(
    { [BLOCK_ID_ATTR]: PAGE_REQUIREMENT },
    schema.nodes.paragraph.create(null, schema.text(PAGE_WORDS))
  );
  dispatchAsOwnUndoStep(view, view.state.tr.insert(at, requirement));
}

/** The page deletes its block whose id is `id`, as a step of its own. */
function deleteBlock(view: EditorView, id: string): void {
  const block = blockWithId(view.state.doc, id);
  if (block === undefined) throw new Error(`the editor holds no block ${id}`);
  dispatchAsOwnUndoStep(view, view.state.tr.delete(block.pos, block.pos + block.node.nodeSize));
}

function sharedManager(view: EditorView): Y.UndoManager {
  const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(view.state)?.undoManager;
  if (manager === undefined) throw new Error("the editor is not bound to shared Undo");
  return manager;
}

/** How many updates `ydoc` emits while `act` runs: what its provider would send. */
function updatesDuring(ydoc: Y.Doc, act: () => void): number {
  let updates = 0;
  const count = () => {
    updates += 1;
  };
  ydoc.on("update", count);
  try {
    act();
  } finally {
    ydoc.off("update", count);
  }
  return updates;
}

/** The block `id` holds its own words and the other writer's list, in the editor and in the
 *  shared document; a block either lacks reads as "". */
function expectListKept(
  { view, ydoc }: Pick<Page, "view" | "ydoc">,
  id: string,
  words: string
): void {
  expect(editorBlockWords(view, id) ?? "").toContain(LISTED);
  expect(sharedBlockWords(ydoc, id) ?? "").toContain(LISTED);
  expect(editorBlockWords(view, id) ?? "").toContain(words);
  expect(sharedBlockWords(ydoc, id) ?? "").toContain(words);
  expect(heldBlockIds(readerBlockSchema, ydoc).has(id)).toBe(true);
}

/** Drops `dataTransfer` on the bottom edge of the block at `pos`, where the editor's drop
 *  indicator puts it: happy-dom lays nothing out, so that block alone is given a box, and the
 *  pointer stands on its edge. */
function dropBelow(view: EditorView, dataTransfer: DataTransfer, pos: number): void {
  const dom = view.nodeDOM(pos) as HTMLElement;
  dom.getBoundingClientRect = () => new window.DOMRect(0, 100, 100, 20) as unknown as DOMRect;
  withDomGlobals(DOM_GLOBALS, () =>
    drag(view, "drop", dataTransfer, { inside: -1, pos: pos + 1 }, 120)
  );
}

test("1(a): an Undo of the page's requirement after another writer put a list in it is declined, the item kept on top and nothing written", async () => {
  await withPage(PLAIN, (page) => {
    const { view, ydoc } = page;
    insertRequirement(view, view.state.doc.child(0).nodeSize);
    anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([PAGE_REQUIREMENT]));
    const manager = sharedManager(view);
    const top = manager.undoStack.at(-1);
    const depth = manager.undoStack.length;

    const updates = updatesDuring(ydoc, () => page.press("Mod-z"));

    expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
    expect(page.declined).toEqual([{ kind: "undo", node: "requirement" }]);
    expect(manager.undoStack.length).toBe(depth);
    expect(manager.undoStack.at(-1)).toBe(top);
    expect(updates).toBe(0);
  });
});

test("1(b): an Undo of a requirement that now holds only another writer's list leaves the whole document as it was, the older edit included, at every press", async () => {
  await withPage(PLAIN, (page) => {
    const { view, ydoc } = page;
    caretAt(view, textStart(view.state.doc, "Before words.") + "Before words.".length);
    typeText(view, " Older");
    insertRequirement(view, view.state.doc.child(0).nodeSize);
    anotherWriter(ydoc, (fragment) => {
      const requirement = elementWithId(fragment, PAGE_REQUIREMENT);
      requirement.delete(0, 1);
      addList(fragment, PAGE_REQUIREMENT);
    });
    const requirement = blockWithId(view.state.doc, PAGE_REQUIREMENT)?.node;
    expect(requirement?.childCount).toBe(1);
    expect(requirement?.child(0).type.name).toBe("bullet_list");
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([PAGE_REQUIREMENT]));
    const manager = sharedManager(view);
    const top = manager.undoStack.at(-1);
    const depth = manager.undoStack.length;
    expect(depth).toBe(2);
    const doc = view.state.doc;
    const bytes = Y.encodeStateAsUpdate(ydoc);

    for (const press of [1, 2]) {
      const updates = updatesDuring(ydoc, () => page.press("Mod-z"));

      expect(editorBlockWords(view, PAGE_REQUIREMENT) ?? "").toContain(LISTED);
      expect(sharedBlockWords(ydoc, PAGE_REQUIREMENT) ?? "").toContain(LISTED);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(bytes);
      expect(view.state.doc.eq(doc)).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe("Before words. Older");
      expect(manager.undoStack.length).toBe(depth);
      expect(manager.undoStack.at(-1)).toBe(top);
      expect(page.declined).toEqual(
        Array.from({ length: press }, () => ({ kind: "undo", node: "requirement" }))
      );
      expect(updates).toBe(0);
    }
  });
});

test("1(c): a Redo of the page's deletion of a requirement into which another writer put a list after the Undo is declined", async () => {
  await withPage(WITH_PLAIN_REQUIREMENT, (page) => {
    const { view, ydoc } = page;
    const words = "A paragraph-only requirement.";
    deleteBlock(view, "r-plain");
    expect(editorBlockWords(view, "r-plain")).toBeUndefined();
    page.press("Mod-z");
    expect(editorBlockWords(view, "r-plain")).toBe(words);
    anotherWriter(ydoc, (fragment) => addList(fragment, "r-plain"));
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set(["r-plain"]));
    const manager = sharedManager(view);
    const top = manager.redoStack.at(-1);
    const depth = manager.redoStack.length;

    const updates = updatesDuring(ydoc, () => page.press("Mod-Shift-z"));

    expectListKept(page, "r-plain", words);
    expect(page.declined).toEqual([{ kind: "redo", node: "requirement" }]);
    expect(manager.redoStack.length).toBe(depth);
    expect(manager.redoStack.at(-1)).toBe(top);
    expect(updates).toBe(0);
  });
});

test("1(e): an Undo of the page's insertion follows the requirement its earlier Undo made again, and is declined once another writer put a list in that one", async () => {
  await withPage(PLAIN, (page) => {
    const { view, ydoc } = page;
    insertRequirement(view, view.state.doc.child(0).nodeSize);
    deleteBlock(view, PAGE_REQUIREMENT);
    expect(editorBlockWords(view, PAGE_REQUIREMENT)).toBeUndefined();
    page.press("Mod-z");
    expect(editorBlockWords(view, PAGE_REQUIREMENT)).toBe(PAGE_WORDS);
    anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([PAGE_REQUIREMENT]));

    const updates = updatesDuring(ydoc, () => page.press("Mod-z"));

    expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
    expect(page.declined).toEqual([{ kind: "undo", node: "requirement" }]);
    expect(updates).toBe(0);
  });
});

test("M1: a shared Undo of the page's typing inside a held block undoes the typing", async () => {
  await withPage(WITH_HELD, (page) => {
    const { view, ydoc } = page;
    caretAt(view, textStart(view.state.doc, "A reader of this") + "A reader".length);
    typeText(view, " typed");
    expect(editorBlockWords(view, HELD_ID)).toContain("A reader typed of this");
    expect(sharedBlockWords(ydoc, HELD_ID)).toContain("A reader typed of this");

    page.press("Mod-z");

    expect(editorBlockWords(view, HELD_ID)).toContain("A reader of this");
    expect(sharedBlockWords(ydoc, HELD_ID)).toContain("A reader of this");
    expect(sharedBlockWords(ydoc, HELD_ID)).not.toContain("typed");
    expect(page.declined).toEqual([]);
  });
});

test("M2: a shared Undo of the page's own paragraph-only requirement removes it", async () => {
  await withPage(WITH_HELD, (page) => {
    const { view, ydoc } = page;
    insertRequirement(view, view.state.doc.child(0).nodeSize);
    expect(editorBlockWords(view, PAGE_REQUIREMENT)).toBe(PAGE_WORDS);
    expect(sharedBlockWords(ydoc, PAGE_REQUIREMENT)).toBe(PAGE_WORDS);

    page.press("Mod-z");

    expect(editorBlockWords(view, PAGE_REQUIREMENT)).toBeUndefined();
    expect(sharedBlockWords(ydoc, PAGE_REQUIREMENT)).toBeUndefined();
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([HELD_ID]));
    expect(page.declined).toEqual([]);
  });
});

test("M4: an edit made after a declined item is undone by the first press, and the next press declines", async () => {
  await withPage(WITH_HELD, (page) => {
    const { view, ydoc } = page;
    insertRequirement(view, view.state.doc.child(0).nodeSize);
    expect(editorBlockWords(view, PAGE_REQUIREMENT)).toBe(PAGE_WORDS);
    anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
    page.press("Mod-z");
    expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
    expect(page.declined).toEqual([{ kind: "undo", node: "requirement" }]);
    caretAt(view, textStart(view.state.doc, "After words.") + "After words.".length);
    typeText(view, " Later");
    expect(view.state.doc.lastChild?.textContent).toBe("After words. Later");

    page.press("Mod-z");

    expect(view.state.doc.lastChild?.textContent).toBe("After words.");
    expect(yWords(ydoc.getXmlFragment("prosemirror"))).not.toContain("Later");
    expect(page.declined).toHaveLength(1);

    page.press("Mod-z");

    expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
    expect(page.declined).toEqual([
      { kind: "undo", node: "requirement" },
      { kind: "undo", node: "requirement" },
    ]);
  });
});

test("M6: a shared Undo of the page's drop of a whole held block puts it back", async () => {
  await withPage(WITH_HELD, (page) => {
    const { view, ydoc } = page;
    const held = blockWithId(view.state.doc, HELD_ID);
    if (held === undefined) throw new Error("the editor holds no held block");
    const words = held.node.textContent;
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, held.pos)));
    const dataTransfer = new window.DataTransfer();
    withDomGlobals(DOM_GLOBALS, () =>
      drag(view, "dragstart", dataTransfer, { inside: held.pos, pos: held.pos })
    );
    dropBelow(view, dataTransfer, textStart(view.state.doc, "After words.") - 1);
    expect(view.state.doc.child(1).textContent).toBe("After words.");
    expect(view.state.doc.child(2).attrs[BLOCK_ID_ATTR]).toBe(HELD_ID);
    expect(view.state.doc.child(2).textContent).toBe(words);
    const dropped = ydoc.getXmlFragment("prosemirror").get(2);
    expect(dropped instanceof Y.XmlElement && dropped.getAttribute(BLOCK_ID_ATTR)).toBe(HELD_ID);

    page.press("Mod-z");

    expect(view.state.doc.child(1).attrs[BLOCK_ID_ATTR]).toBe(HELD_ID);
    expect(view.state.doc.child(1).textContent).toBe(words);
    expect(view.state.doc.child(2).textContent).toBe("After words.");
    const shared = ydoc.getXmlFragment("prosemirror").get(1);
    expect(shared instanceof Y.XmlElement && shared.getAttribute(BLOCK_ID_ATTR)).toBe(HELD_ID);
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([HELD_ID]));
    expect(page.declined).toEqual([]);
  });
});

test("a shared Undo of the page's move of a requirement whose replay would cut another writer's list out with it is declined and reported once", async () => {
  await withPage(WITH_PLAIN_REQUIREMENT, (page) => {
    const { view, ydoc } = page;
    const words = "A paragraph-only requirement.";
    const block = blockWithId(view.state.doc, "r-plain");
    if (block === undefined) throw new Error("the editor holds no r-plain");
    const tr = view.state.tr;
    expect(
      moveOutlineRange(tr, block.pos, block.pos + block.node.nodeSize, view.state.doc.content.size)
    ).toBe(true);
    dispatchAsOwnUndoStep(view, tr);
    expect(view.state.doc.lastChild?.attrs[BLOCK_ID_ATTR]).toBe("r-plain");
    anotherWriter(ydoc, (fragment) => addList(fragment, "r-plain"));
    expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set(["r-plain"]));

    const updates = updatesDuring(ydoc, () => page.press("Mod-z"));

    expectListKept(page, "r-plain", words);
    expect(view.state.doc.lastChild?.attrs[BLOCK_ID_ATTR]).toBe("r-plain");
    expect(page.declined).toEqual([{ kind: "undo", node: "requirement" }]);
    expect(updates).toBe(0);
  });
});

test("M3: a local Undo of the page's typing inside a held block undoes the typing", async () => {
  await withPage(
    WITH_HELD,
    (page) => {
      const { view, ydoc } = page;
      caretAt(view, textStart(view.state.doc, "A reader of this") + "A reader".length);
      typeText(view, " typed");
      expect(editorBlockWords(view, HELD_ID)).toContain("A reader typed of this");
      expect(sharedBlockWords(ydoc, HELD_ID)).toContain("A reader typed of this");

      page.press("Mod-z");

      expect(editorBlockWords(view, HELD_ID)).toContain("A reader of this");
      expect(sharedBlockWords(ydoc, HELD_ID)).toContain("A reader of this");
      expect(sharedBlockWords(ydoc, HELD_ID)).not.toContain("typed");
      expect(page.declined).toEqual([]);
    },
    { undo: "local" }
  );
});

test("a local Undo after another writer put a list in the page's requirement, once the binding has adopted the document, leaves the requirement and the list", async () => {
  await withPage(
    PLAIN,
    (page) => {
      const { view, ydoc } = page;
      insertRequirement(view, view.state.doc.child(0).nodeSize);
      anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
      expect(heldBlockIds(readerBlockSchema, ydoc)).toEqual(new Set([PAGE_REQUIREMENT]));

      page.press("Mod-z");

      expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
    },
    { undo: "local" }
  );
});

/** Runs `held` on the editor of `ydoc`, a document of `BLOCKS` paragraphs, while its build is held
 *  after the first batch (`betweenBatches`), before the binding adopts the document; and `run`
 *  on it once built, after `held` has run. */
async function withTheBuildHeld(
  ydoc: Y.Doc,
  held: (view: EditorView) => void,
  run: (page: Page) => void,
  options: Parameters<typeof withMarksEditor>[2] = {}
): Promise<void> {
  let building: EditorView | undefined;
  let ran = false;
  await withPage(
    ydoc,
    (page) => {
      expect(ran).toBe(true);
      run(page);
    },
    {
      ...options,
      beforeBuild(view) {
        building = view;
      },
      async betweenBatches(done) {
        await endOfTask();
        if (done !== 1) return;
        if (building === undefined) throw new Error("the build never handed over its view");
        expect(building.state.doc.childCount).toBeLessThan(BLOCKS);
        expect(yUndoPluginKey.getState(building.state)).toBeUndefined();
        held(building);
        ran = true;
      },
    }
  );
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
  await withTheBuildHeld(
    ydoc,
    (view) => {
      insertRequirement(view, 0);
      anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
      const shared = elementWithId(ydoc.getXmlFragment("prosemirror"), PAGE_REQUIREMENT);
      expect(childNames(shared)).toEqual(["paragraph", "bullet_list"]);

      const drawn = view.state.doc.child(0);
      expect(drawn.attrs[BLOCK_ID_ATTR]).toBe(PAGE_REQUIREMENT);
      expect(childNames(drawn)).toEqual(childNames(shared));
      expect(drawn.textContent).toBe(`${PAGE_WORDS}${LISTED}`);
      expect(view.state.doc.child(1).textContent).toBe(paragraph(0));
    },
    (page) => {
      expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS);
      expect(page.view.state.doc.child(1).textContent).toBe(paragraph(0));
    },
    { undo: "local" }
  );
});

test("a local Undo while the build is held between batches, after another writer put a list in the page's requirement, leaves the requirement and the list", async () => {
  const ydoc = await widenedYDoc(paragraphs(BLOCKS));
  await withTheBuildHeld(
    ydoc,
    (view) => {
      insertRequirement(view, 0);
      expect(sharedBlockWords(ydoc, PAGE_REQUIREMENT)).toBe(PAGE_WORDS);
      anotherWriter(ydoc, (fragment) => addList(fragment, PAGE_REQUIREMENT));
      expect(sharedBlockWords(ydoc, PAGE_REQUIREMENT)).toContain(LISTED);

      expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);

      expectListKept({ view, ydoc }, PAGE_REQUIREMENT, PAGE_WORDS);
    },
    (page) => expectListKept(page, PAGE_REQUIREMENT, PAGE_WORDS),
    { undo: "local" }
  );
});
