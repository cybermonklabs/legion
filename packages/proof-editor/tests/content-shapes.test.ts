/**
 * A block holding a content shape the manifest reads and does not create (a requirement, check,
 * plan task or reading holding a list) in the reader editor: built from the shared document rather
 * than deleted from it, edited as text, never changed in structure, never removed whole while
 * the shape is not creatable, and never created by a write.
 */

import { expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  NodeSelection,
  Plugin,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  absolutePositionToRelativePosition,
  yCursorPluginKey,
  ySyncPluginKey,
} from "y-prosemirror";
import { Awareness, applyAwarenessUpdate, encodeAwarenessUpdate } from "y-protocols/awareness";
import * as Y from "yjs";
import { type BlockSchema, creatable } from "../src/block-schema.js";
import type { ContentShape } from "../src/content-shape-entries";
import { heldBlockIds } from "../src/held-blocks";
import type { EditDeclined } from "../src/lib";
import { BLOCK_ID_ATTR } from "../src/lib-headless.js";
import { visibleSiblings } from "../src/outliner-folds";
import { moveOutlineRange, moveSelectedOutline, sectionEnd } from "../src/outliner-structure";
import { endOfTask } from "../src/progressive-build";
import { dispatchAsOwnUndoStep } from "../src/shared-undo";
import { UncreatableShapeError } from "../src/uncreatable-shape-error";
import {
  CONTENT_SHAPE_SINCE,
  corpusFile,
  corpusFiles,
  creatorBlockSchema,
  readerBlockSchema,
  widenedYDoc,
} from "./content-shapes-fixture";
import { type MarksEditor, press, typeText, withMarksEditor } from "./marks-editor";
import { HOST, labels } from "./menu-dom";
import { DOM_GLOBALS, drag, pasteClipboard, withDomGlobals } from "./paste";

/** The corpus's requirement holding a paragraph and then a list. */
const REQUIREMENT = corpusFile("requirement", "paragraph-then-list");
const REQUIREMENT_ID = "r-paragraph-then-list";

/** A requirement holding a paragraph and a three-item list whose last item is empty, between two
 *  paragraphs, for the keys a person presses in a list. */
const KEYS_DOC = [
  "Before words.",
  "",
  ":::requirement{#r-keys}",
  "The opening paragraph of the requirement.",
  "",
  "- First item words",
  "- Second item words",
  "-",
  ":::",
  "",
  "After words.",
  "",
].join("\n");

interface Reader extends MarksEditor {
  /** Each declined edit the editor reported, in order. */
  readonly declined: EditDeclined[];
  /** How many local edits the editor reported. */
  localEdits(): number;
}

/** Runs `run` against a reader editor of the release's manifest (or `blockSchema`) over a shared
 *  document a writer of the widened shape stored from `seed`, or over the document `seed`. */
async function withReader(
  seed: string | Y.Doc,
  run: (reader: Reader) => void | Promise<void>,
  options: Parameters<typeof withMarksEditor>[2] = {}
): Promise<void> {
  const declined: EditDeclined[] = [];
  let localEdits = 0;
  await withMarksEditor(
    typeof seed === "string" ? await widenedYDoc(seed) : seed,
    (editor) => run({ ...editor, declined, localEdits: () => localEdits }),
    {
      blockSchema: readerBlockSchema,
      onEditDeclined: (edit) => declined.push(edit),
      onLocalEdit: () => {
        localEdits += 1;
      },
      undo: "shared",
      ...options,
    }
  );
}

function yText(ydoc: Y.Doc): string {
  return ydoc.getXmlFragment("prosemirror").toString();
}

/** The block of `doc` whose id is `id`, with its position. */
function blockWithId(doc: ProseMirrorNode, id: string): { node: ProseMirrorNode; pos: number } {
  let found: { node: ProseMirrorNode; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (found === undefined && node.attrs[BLOCK_ID_ATTR] === id) found = { node, pos };
    return found === undefined;
  });
  if (found === undefined) throw new Error(`no block ${id}`);
  return found;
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

/** The position inside the first empty text block of the block whose id is `id`. */
function emptyTextIn(doc: ProseMirrorNode, id: string): number {
  const { node, pos } = blockWithId(doc, id);
  let at = -1;
  node.descendants((child, offset) => {
    if (at === -1 && child.isTextblock && child.content.size === 0) at = pos + 1 + offset + 1;
    return at === -1;
  });
  if (at === -1) throw new Error(`${id} holds no empty text block`);
  return at;
}

function caretAt(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, pos)));
}

/** Runs `act` and checks that neither the editor's document nor the shared one changed. */
function expectKept({ view, ydoc }: Reader, act: () => void): void {
  const doc = view.state.doc;
  const shared = yText(ydoc);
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
  expect(view.state.doc.eq(doc)).toBe(true);
  expect(yText(ydoc)).toBe(shared);
  expect(updates).toBe(0);
}

/** A cut as the browser delivers it to the editor: ProseMirror's own listener writes the
 *  clipboard and deletes the selection unless a `handleDOMEvents.cut` takes the event. */
function cut(view: EditorView): { event: ClipboardEvent; text: string; html: string } {
  const clipboardData = new window.DataTransfer();
  const event = new window.ClipboardEvent("cut", {
    bubbles: true,
    cancelable: true,
    clipboardData,
  });
  withDomGlobals(DOM_GLOBALS, () => view.dom.dispatchEvent(event));
  return {
    event: event as unknown as ClipboardEvent,
    html: clipboardData.getData("text/html"),
    text: clipboardData.getData("text/plain"),
  };
}

for (const file of corpusFiles()) {
  test(`${file.name}: a block received from Yjs survives in the view and in Yjs`, async () => {
    const widened = await widenedYDoc(`Before words.\n\n${file.markdown}\nAfter words.\n`);
    const late = /late-[a-z_]+-\d+/.exec(file.markdown)?.[0];
    if (late === undefined) throw new Error(`${file.name} holds no late word`);
    await withMarksEditor(
      new Y.Doc(),
      ({ view, ydoc }) => {
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(widened));
        for (const id of file.widened) {
          const { node } = blockWithId(view.state.doc, id);
          expect(node.type.name).toBe(file.type);
          expect(node.type.contentMatch.matchFragment(node.content)?.validEnd).not.toBe(true);
        }
        expect(view.state.doc.textContent).toContain(late);
        expect(yText(ydoc)).toContain(late);
        for (const id of file.widened) expect(yText(ydoc)).toContain(id);
      },
      { blockSchema: readerBlockSchema }
    );
  });
}

test("typing inside an item, and a paste of inline text inside one item, apply", async () => {
  await withReader(KEYS_DOC, ({ view, ydoc }) => {
    caretAt(view, textStart(view.state.doc, "First item words") + "First item words".length);
    typeText(view, "!");
    expect(view.state.doc.textContent).toContain("First item words!");
    expect(yText(ydoc)).toContain("!");
    caretAt(view, textStart(view.state.doc, "Second item words") + "Second".length);
    withDomGlobals(DOM_GLOBALS, () => pasteClipboard(view, { text: "pasted" }));
    expect(view.state.doc.textContent).toContain("Secondpasted item words");
    expect(yText(ydoc)).toContain("pasted");
  });
});

test("an edit in a neighbouring paragraph applies and leaves the widened block's Yjs bytes as they were", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, ({ view, ydoc }) => {
    const element = () =>
      ydoc
        .getXmlFragment("prosemirror")
        .toArray()
        .find((child) => child instanceof Y.XmlElement && child.nodeName === "requirement");
    const before = element()?.toString();
    expect(before).toContain("late-requirement-1");
    caretAt(view, textStart(view.state.doc, "Before words.") + "Before words.".length);
    typeText(view, " More.");
    expect(view.state.doc.child(0).textContent).toBe("Before words. More.");
    expect(element()?.toString()).toBe(before);
  });
});

/**
 * Drops `dataTransfer` on the top or bottom edge of the block at `pos`, where the editor's drop
 * indicator (prosemirror-drop-indicator), which reads every block's box, puts it. happy-dom lays
 * nothing out, so that block alone is given a box below every other, and the pointer stands on
 * its edge; the position the view reads off the pointer is inside the block.
 */
function dropAtEdge(
  view: EditorView,
  dataTransfer: DataTransfer,
  pos: number,
  edge: "top" | "bottom"
): void {
  const dom = view.nodeDOM(pos) as HTMLElement;
  dom.getBoundingClientRect = () => new window.DOMRect(0, 100, 100, 20) as unknown as DOMRect;
  withDomGlobals(DOM_GLOBALS, () =>
    drag(view, "drop", dataTransfer, { inside: -1, pos: pos + 1 }, edge === "top" ? 100 : 120)
  );
}

const STRUCTURE: readonly [string, (reader: Reader) => void][] = [
  [
    "Enter on an empty last item",
    ({ press, view }) => {
      caretAt(view, emptyTextIn(view.state.doc, "r-keys"));
      expect(view.state.selection.$from.parent.content.size).toBe(0);
      press("Enter");
    },
  ],
  [
    "Backspace at an item's start",
    ({ press, view }) => {
      caretAt(view, textStart(view.state.doc, "Second item words"));
      press("Backspace");
    },
  ],
  [
    "Shift-Tab",
    ({ press, view }) => {
      caretAt(view, textStart(view.state.doc, "Second item words") + 2);
      press("Shift-Tab");
    },
  ],
  [
    "Tab",
    ({ press, view }) => {
      caretAt(view, textStart(view.state.doc, "Second item words") + 2);
      press("Tab");
    },
  ],
  [
    "a delete across the block's edge",
    ({ press, view }) => {
      const from = textStart(view.state.doc, "Before words.") + 3;
      const to = textStart(view.state.doc, "First item words") + 3;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
      press("Backspace");
    },
  ],
  [
    "a drop of a paragraph into the block",
    ({ view }) => {
      const after = textStart(view.state.doc, "After words.") - 1;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, after)));
      const dataTransfer = new window.DataTransfer();
      withDomGlobals(DOM_GLOBALS, () =>
        drag(view, "dragstart", dataTransfer, { inside: after, pos: after })
      );
      expect(view.dragging).not.toBeNull();
      dropAtEdge(view, dataTransfer, textStart(view.state.doc, "Second item words") - 1, "top");
    },
  ],
  [
    "a paste of a list",
    ({ view }) => {
      caretAt(view, textStart(view.state.doc, "Second item words") + 2);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(view, { text: "- pasted one\n- pasted two\n" })
      );
    },
  ],
  [
    "a paste of more than one paragraph",
    ({ view }) => {
      caretAt(view, textStart(view.state.doc, "Second item words") + 2);
      withDomGlobals(DOM_GLOBALS, () =>
        pasteClipboard(view, { text: "First pasted.\n\nSecond pasted.\n" })
      );
    },
  ],
  [
    "a native edit read back from the DOM across the block's paragraph and an item",
    ({ view }) => {
      const { schema } = view.state;
      const from = textStart(view.state.doc, "The opening paragraph") + "The".length;
      const to = textStart(view.state.doc, "First item words") + "First".length;
      view.dispatch(
        view.state.tr.replace(
          from,
          to,
          new Slice(Fragment.from(schema.nodes.paragraph.create(null, schema.text("x"))), 1, 1)
        )
      );
    },
  ],
];

for (const [name, act] of STRUCTURE) {
  test(`${name} inside a held block is declined, every word kept, with no notice`, async () => {
    await withReader(KEYS_DOC, (reader) => {
      expectKept(reader, () => act(reader));
      expect(reader.declined).toEqual([]);
    });
  });
}

test("a cut across the block's edge is declined with the clipboard untouched and no notice", async () => {
  await withReader(KEYS_DOC, (reader) => {
    const { view } = reader;
    const from = textStart(view.state.doc, "Before words.") + 3;
    const to = textStart(view.state.doc, "First item words") + 3;
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
    expectKept(reader, () => {
      const { event, html, text } = cut(view);
      expect(event.defaultPrevented).toBe(true);
      expect(text).toBe("");
      expect(html).toBe("");
    });
    expect(reader.declined).toEqual([]);
  });
});

test("select-all then Delete is declined, every word kept, naming the block's type once", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, (reader) => {
    const { press, view } = reader;
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    expectKept(reader, () => press("Backspace"));
    expect(reader.declined).toEqual([{ kind: "deletion", node: "requirement" }]);
  });
});

for (const type of ["requirement", "check", "plan_task", "reading"] as const) {
  test(`a selected ${type}'s delete is declined, every word kept, naming its type once`, async () => {
    const file = corpusFile(type, "paragraph-then-list");
    await withReader(`Before words.\n\n${file.markdown}\nAfter words.\n`, (reader) => {
      const { press, view } = reader;
      const { pos } = blockWithId(view.state.doc, file.widened[0] ?? "");
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
      expectKept(reader, () => press("Backspace"));
      expect(reader.declined).toEqual([{ kind: "deletion", node: type }]);
    });
  });
}

test("select-all over a check and a requirement that both hold lists names the first in document order", async () => {
  const check = corpusFile("check", "paragraph-then-list");
  await withReader(`${check.markdown}\n${REQUIREMENT.markdown}`, (reader) => {
    const { press, view } = reader;
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    expectKept(reader, () => press("Backspace"));
    expect(reader.declined).toEqual([{ kind: "deletion", node: "check" }]);
  });
});

for (const how of ["a node selection", "select-all"] as const) {
  test(`a cut of the whole block by ${how} is declined with the clipboard untouched, naming the block once`, async () => {
    await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, (reader) => {
      const { view } = reader;
      const { pos } = blockWithId(view.state.doc, REQUIREMENT_ID);
      view.dispatch(
        view.state.tr.setSelection(
          how === "select-all"
            ? new AllSelection(view.state.doc)
            : NodeSelection.create(view.state.doc, pos)
        )
      );
      expectKept(reader, () => {
        const { event, html, text } = cut(view);
        expect(event.defaultPrevented).toBe(true);
        expect(text).toBe("");
        expect(html).toBe("");
      });
      expect(reader.declined).toEqual([{ kind: "deletion", node: "requirement" }]);
    });
  });
}

/** A heading whose section holds the corpus's requirement, then the next heading's section. */
const SECTIONS = `# Heading\n\nIntro words.\n\n${REQUIREMENT.markdown}\n# Next heading\n\nTail words.\n`;

/** Each gesture that moves a heading's section: what it sets up, which may stamp the headings'
 *  derived ids, and the move itself. */
const MOVES: readonly [string, (view: EditorView) => void, (view: EditorView) => void][] = [
  [
    "the outline keys",
    (view) => {
      view.focus();
      caretAt(view, textStart(view.state.doc, "Heading") + 2);
    },
    (view) => {
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
    },
  ],
  [
    "a handle button",
    (view) => {
      // What the handle's control does with its arrow key (./outliner-controls.ts).
      view.dispatch(
        view.state.tr
          .setSelection(NodeSelection.create(view.state.doc, 0))
          .setMeta("addToHistory", false)
      );
    },
    (view) => {
      const tr = moveSelectedOutline(view.state, 1, visibleSiblings(view.state));
      if (tr === undefined) throw new Error("the outline offers no move");
      dispatchAsOwnUndoStep(view, tr);
    },
  ],
  [
    "the handle's drag",
    (view) => caretAt(view, 2),
    (view) => {
      // What the handle's drop does with its source and destination (./outliner-controls.ts).
      const tr = view.state.tr;
      expect(
        moveOutlineRange(tr, 0, sectionEnd(view.state.doc, 0), view.state.doc.content.size)
      ).toBe(true);
      dispatchAsOwnUndoStep(view, tr.scrollIntoView());
    },
  ],
];

for (const [name, prepare, move] of MOVES) {
  test(`a move by ${name} of a heading whose section holds the block is declined, naming the block once`, async () => {
    await withReader(SECTIONS, (reader) => {
      prepare(reader.view);
      expectKept(reader, () => move(reader.view));
      expect(reader.declined).toEqual([{ kind: "move", node: "requirement" }]);
    });
  });
}

test("a trial apply of a deletion that nobody dispatches reports nothing", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, (reader) => {
    const { view } = reader;
    const { node, pos } = blockWithId(view.state.doc, REQUIREMENT_ID);
    const tried = view.state.apply(view.state.tr.delete(pos, pos + node.nodeSize));
    expect(tried.doc.eq(view.state.doc)).toBe(true);
    expect(reader.declined).toEqual([]);
    expect(reader.localEdits()).toBe(0);
  });
});

for (const undo of ["shared", "local"] as const) {
  test(`a local edit that applies is reported once, and an undo, a redo, another writer's change, a load, a declined edit, a selection and the peer cursors' redraws are not (${undo})`, async () => {
    const ydoc = await widenedYDoc(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`);
    const awareness = new Awareness(ydoc);
    const bob = new Awareness(new Y.Doc());
    try {
      await withReader(
        ydoc,
        async (reader) => {
          const { press, view } = reader;
          for (let frame = 0; yCursorPluginKey.get(view.state) === undefined; frame += 1) {
            if (frame > 120) throw new Error("the cursor plugin was not installed");
            const { promise, resolve } = Promise.withResolvers<void>();
            window.requestAnimationFrame(() => resolve());
            await promise;
          }
          let redraws = 0;
          view.updateState(
            view.state.reconfigure({
              plugins: [
                ...view.state.plugins,
                new Plugin({
                  filterTransaction(tr: Transaction) {
                    if (tr.getMeta(yCursorPluginKey)?.awarenessUpdated === true) redraws += 1;
                    return true;
                  },
                }),
              ],
            })
          );
          caretAt(view, textStart(view.state.doc, "Before words.") + 2);
          typeText(view, "x");
          expect(reader.localEdits()).toBe(1);
          typeText(view, "y");
          expect(reader.localEdits()).toBe(2);
          press("Mod-z");
          expect(view.state.doc.child(0).textContent).toBe("Before words.");
          press("Mod-Shift-z");
          expect(view.state.doc.child(0).textContent).toBe("Bexyfore words.");
          expect(reader.localEdits()).toBe(2);

          const peer = new Y.Doc();
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(reader.ydoc));
          const last = peer.getXmlFragment("prosemirror").get(2) as Y.XmlElement;
          (last.get(0) as Y.XmlText).insert(0, "Peer ");
          Y.applyUpdate(reader.ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(reader.ydoc)));
          expect(view.state.doc.child(2).textContent).toBe("Peer After words.");

          view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
          press("Backspace");
          expect(reader.declined).toHaveLength(1);
          caretAt(view, 2);

          const fragment = reader.ydoc.getXmlFragment("prosemirror");
          const binding = ySyncPluginKey.getState(view.state)?.binding;
          const caret = absolutePositionToRelativePosition(1, fragment, binding.mapping);
          bob.setLocalStateField("user", { color: "#b45309", name: "bob" });
          bob.setLocalStateField("cursor", { anchor: caret, head: caret });
          applyAwarenessUpdate(awareness, encodeAwarenessUpdate(bob, [bob.clientID]), "peer");
          await endOfTask();
          view.dom.dispatchEvent(new window.FocusEvent("focusout"));
          await endOfTask();
          expect(redraws).toBeGreaterThan(0);
          expect(reader.localEdits()).toBe(2);

          reader.handle.setMarkdown("A loaded paragraph.\n");
          expect(view.state.doc.textContent).toBe("A loaded paragraph.");
          expect(reader.localEdits()).toBe(2);
        },
        { awareness, undo }
      );
    } finally {
      awareness.destroy();
      bob.destroy();
    }
  });
}

/** The text of `ydoc`'s shared document, without the marks the editor writes around it. */
function yWords(ydoc: Y.Doc): string {
  const words = (node: Y.XmlFragment | Y.XmlElement | Y.XmlText): string =>
    node instanceof Y.XmlText
      ? (node.toDelta() as { insert: unknown }[])
          .map(({ insert }) => (typeof insert === "string" ? insert : ""))
          .join("")
      : node
          .toArray()
          .map((child) => words(child as Y.XmlElement | Y.XmlText))
          .join("");
  return words(ydoc.getXmlFragment("prosemirror"));
}
test("a native drop of a selection that holds the whole block keeps it, its id and every word, at the drop point", async () => {
  await withReader(`Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`, (reader) => {
    const { view, ydoc } = reader;
    const { node, pos } = blockWithId(view.state.doc, REQUIREMENT_ID);
    const words = node.textContent;
    view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
    const dataTransfer = new window.DataTransfer();
    withDomGlobals(DOM_GLOBALS, () => drag(view, "dragstart", dataTransfer, { inside: pos, pos }));
    expect(view.dragging).not.toBeNull();
    dropAtEdge(view, dataTransfer, textStart(view.state.doc, "After words.") - 1, "bottom");
    expect(view.state.doc.child(1).textContent).toBe("After words.");
    const moved = view.state.doc.child(2);
    expect(moved.type.name).toBe("requirement");
    expect(moved.attrs[BLOCK_ID_ATTR]).toBe(REQUIREMENT_ID);
    expect(moved.textContent).toBe(words);
    expect(yText(ydoc)).toContain("late-requirement-1");
    expect(reader.declined).toEqual([]);
  });
});

test("with a manifest whose entry is creatable, select-all then Delete removes the block", async () => {
  await withReader(
    `Before words.\n\n${REQUIREMENT.markdown}\nAfter words.\n`,
    (reader) => {
      const { press, view, ydoc } = reader;
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      press("Backspace");
      expect(view.state.doc.textContent).toBe("");
      expect(yText(ydoc)).not.toContain("late-requirement-1");
      expect(reader.declined).toEqual([]);
    },
    { blockSchema: creatorBlockSchema }
  );
});

/** The release's manifest with a `block+` entry on `list_item` too, which no editor of it
 *  creates. */
const LIST_ITEM_READER: BlockSchema = {
  ...readerBlockSchema,
  nodes: (readerBlockSchema.nodes ?? []).map((node) =>
    node.name === "list_item"
      ? {
          ...node,
          content_versions: { "block+": { since: CONTENT_SHAPE_SINCE, creatable_since: null } },
        }
      : node
  ),
};

/** A shared document holding a list whose one item opens with a nested list, and that item's id. */
async function itemOpeningWithAList(): Promise<{ ydoc: Y.Doc; id: string }> {
  const ydoc = await widenedYDoc(
    "Before words.\n\n- Opening words.\n\n  - Nested words late-item-1\n\nAfter words.\n"
  );
  const list = ydoc.getXmlFragment("prosemirror").get(1);
  const item = list instanceof Y.XmlElement ? list.get(0) : undefined;
  if (!(item instanceof Y.XmlElement) || item.nodeName !== "list_item") {
    throw new Error("the document's second block is a list of one item");
  }
  item.delete(0, 1);
  const id = item.getAttribute(BLOCK_ID_ATTR);
  if (typeof id !== "string") throw new Error("the list item holds no id");
  return { ydoc, id };
}

test("with a manifest that reads a list item opening with a list and creates none, the editor declines that item's removal and the restore keeps the same item", async () => {
  const { ydoc, id } = await itemOpeningWithAList();
  expect(heldBlockIds(LIST_ITEM_READER, ydoc)).toEqual(new Set([id]));
  await withReader(
    ydoc,
    (reader) => {
      const { press, view } = reader;
      const { node, pos } = blockWithId(view.state.doc, id);
      expect(node.type.name).toBe("list_item");
      expect(node.firstChild?.type.name).toBe("bullet_list");
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
      expectKept(reader, () => press("Backspace"));
      expect(reader.declined).toEqual([{ kind: "deletion", node: "list_item" }]);
    },
    { blockSchema: LIST_ITEM_READER }
  );
});

/** The release's manifest whose requirement also reads `paragraph+ bullet_list?`, which an editor
 *  of it creates, keyed after `block+` as the server writes an entry's keys. */
const NARROWER_CREATED: BlockSchema = {
  ...readerBlockSchema,
  types: readerBlockSchema.types.map((type) =>
    type.name === "requirement"
      ? {
          ...type,
          content_versions: {
            ...type.content_versions,
            "paragraph+ bullet_list?": {
              since: CONTENT_SHAPE_SINCE,
              creatable_since: CONTENT_SHAPE_SINCE,
            },
          },
        }
      : type
  ),
};

test("where a requirement's children keep two wider rules the narrower decides, alike for the editor, its writes and the restore: a list after a paragraph, which the manifest creates, is held by none, and a heading, which it does not, by all three", async () => {
  const heading = corpusFile("requirement", "heading-quote-code");
  const ydoc = await widenedYDoc(
    `Before words.\n\n${REQUIREMENT.markdown}\n${heading.markdown}\nAfter words.\n`
  );
  expect(heldBlockIds(NARROWER_CREATED, ydoc)).toEqual(new Set(["r-heading-quote-code"]));
  await withReader(
    ydoc,
    (reader) => {
      const { handle, press, view } = reader;
      const held = blockWithId(view.state.doc, "r-heading-quote-code").pos;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, held)));
      expectKept(reader, () => press("Backspace"));
      const created = blockWithId(view.state.doc, REQUIREMENT_ID).pos;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, created)));
      press("Backspace");
      expect(reader.declined).toEqual([{ kind: "deletion", node: "requirement" }]);
      expect(yText(ydoc)).toContain("late-requirement-4");
      expect(yText(ydoc)).not.toContain("late-requirement-1");
      expect(() => handle.setMarkdown(heading.markdown)).toThrow(UncreatableShapeError);
      handle.setMarkdown(REQUIREMENT.markdown);
      expect(blockWithId(view.state.doc, REQUIREMENT_ID).node.child(1).type.name).toBe(
        "bullet_list"
      );
    },
    { blockSchema: NARROWER_CREATED }
  );
});

for (const marker of ["- ", "1. ", "# ", "> "]) {
  test(`typing ${JSON.stringify(marker)} at an item's start inserts that text`, async () => {
    await withReader(KEYS_DOC, ({ view, ydoc }) => {
      caretAt(view, textStart(view.state.doc, "Second item words"));
      for (const character of marker) typeText(view, character);
      expect(view.state.selection.$from.parent.textContent).toBe(`${marker}Second item words`);
      expect(blockWithId(view.state.doc, "r-keys").node.child(1).childCount).toBe(3);
      expect(yWords(ydoc)).toContain(`${marker}Second item words`);
    });
  });
}

/** The shared document of `KEYS_DOC` with an empty paragraph after the requirement's list. */
async function keysWithEmptyParagraph(): Promise<Y.Doc> {
  const ydoc = await widenedYDoc(KEYS_DOC);
  const requirement = ydoc
    .getXmlFragment("prosemirror")
    .toArray()
    .find(
      (child): child is Y.XmlElement =>
        child instanceof Y.XmlElement && child.nodeName === "requirement"
    );
  if (requirement === undefined) throw new Error("the document holds no requirement");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.setAttribute(BLOCK_ID_ATTR, "p-empty-in-requirement");
  requirement.insert(requirement.length, [paragraph]);
  return ydoc;
}

for (const where of ["an empty item", "an empty paragraph after the list"] as const) {
  test(`with the caret in ${where} of the block, the insert menu offers Image and Link and no block`, async () => {
    const declined: EditDeclined[] = [];
    await withMarksEditor(
      await keysWithEmptyParagraph(),
      ({ handle, view }) => {
        const line =
          where === "an empty item"
            ? emptyTextIn(view.state.doc, "r-keys")
            : blockWithId(view.state.doc, "p-empty-in-requirement").pos + 1;
        caretAt(view, line);
        expect(view.state.selection.$from.parent.content.size).toBe(0);
        view.focus();
        handle.setInsertHost(HOST);
        typeText(view, "/");
        expect(labels(view)).toEqual(["Image", "Link"]);
        expect(() => view.dispatch(view.state.tr)).not.toThrow();
        expect(() => typeText(view, "i")).not.toThrow();
        expect(labels(view)).toEqual(["Image"]);
      },
      { blockSchema: readerBlockSchema, onEditDeclined: (edit) => declined.push(edit) }
    );
    expect(declined).toEqual([]);
  });
}

test("an editable setMarkdown of a requirement holding a list throws an UncreatableShapeError, and of a block it may not create yet a plain Error", async () => {
  // The shipped manifest creates every type it declares, so the row stages plan_role a version
  // above it: a block of a type the editor may not create yet.
  const stagedRole: BlockSchema = {
    ...readerBlockSchema,
    types: readerBlockSchema.types.map((type) =>
      type.name === "plan_role" ? { ...type, creatable_since: readerBlockSchema.version + 1 } : type
    ),
  };
  await withReader(
    "Before words.\n",
    ({ handle, view }) => {
      expect(() => handle.setMarkdown(REQUIREMENT.markdown)).toThrow(UncreatableShapeError);
      expect(view.state.doc.textContent).toBe("Before words.");
      let refusal: unknown;
      try {
        handle.setMarkdown(':::plan_role{#p-role type="implementer"}\nA role.\n:::\n');
      } catch (error) {
        refusal = error;
      }
      expect(refusal).toBeInstanceOf(Error);
      expect(refusal).not.toBeInstanceOf(UncreatableShapeError);
      expect((refusal as Error).name).toBe("Error");
    },
    { blockSchema: stagedRole }
  );
});

test("a read-only setMarkdown of a requirement holding a list draws it typed", async () => {
  await withReader(
    "Before words.\n",
    ({ handle, view }) => {
      handle.setMarkdown(REQUIREMENT.markdown);
      const { node } = blockWithId(view.state.doc, REQUIREMENT_ID);
      expect(node.type.name).toBe("requirement");
      expect(node.child(1).type.name).toBe("bullet_list");
      expect(node.textContent).toContain("late-requirement-1");
    },
    { access: "read" }
  );
});

test("a content shape is no element's numbers", () => {
  const shape: ContentShape = {
    node: "requirement",
    rule: "block+",
    readFrom: 20,
    createFrom: null,
  };
  // @ts-expect-error A content shape shares no member with an element's numbers, whose absent
  // creatable_since `creatable` reads as 1.
  expect(creatable(20, shape)).toBe(true);
});
