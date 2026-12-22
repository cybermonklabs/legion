import { expect, setSystemTime, test } from "bun:test";
import { isPendingPictureAddress } from "@legion/contracts";
import { redoDepth, undoDepth } from "@milkdown/kit/prose/history";
import type { Node } from "@milkdown/kit/prose/model";
import { EditorState, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { yDocToProsemirrorJSON, ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR, blockIdOf } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import {
  dispatchPartsAsOwnUndoStep,
  EditorUndoManager,
  PartTargetGone,
  sharedUndoBatchPlugin,
} from "../src/shared-undo";
import { runTableAction } from "../src/table-commands";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { checkListKeyCarets, type Item, itemsOf, LIST_KEYS, LIST_KINDS } from "./list-key-carets";
import { keyEvent, pressKey, typeText, withMarksEditor } from "./marks-editor";
import { BLOCKS, everyBlockText, paragraph, paragraphs } from "./progressive-build-fixture";
import {
  documentTable,
  placeInCell,
  TABLE_ACTIONS,
  TABLE_DOCUMENT,
  tableContext,
} from "./table-actions";
import { endOfParagraph, LOCAL_UNDO, type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

const DOCUMENT = "Alpha\n\nBravo";

function managerOf(view: EditorView): Y.UndoManager {
  const manager: Y.UndoManager | undefined = yUndoPluginKey.getState(view.state)?.undoManager;
  if (!manager) throw new Error("the editor is not bound to Yjs undo");
  return manager;
}

function beforeInput(view: EditorView, inputType: "historyUndo" | "historyRedo"): InputEvent {
  const event = new window.InputEvent("beforeinput", {
    bubbles: true,
    cancelable: true,
    inputType,
  });
  view.dispatchEvent(event);
  return event;
}

function typeAtEnd(view: EditorView, index: number, text: string): void {
  const at = endOfParagraph(view.state.doc, index);
  view.dispatch(view.state.tr.insertText(text, at, at));
}

function peerWord({ bob, sync }: Room, index = 1): void {
  const at = endOfParagraph(bob.state.doc, index) - bob.state.doc.child(index).content.size;
  bob.dispatch(bob.state.tr.insertText("W", at, at));
  sync();
}

function expectText(
  { alice, aliceDoc, bob, bobDoc, observer, observerDoc, server }: Room,
  ...text: string[]
): void {
  for (const view of [alice, bob, ...(observer ? [observer.view] : [])]) {
    expect(view.state.doc.content.content.map((node) => node.textContent)).toEqual(text);
  }
  for (const doc of [aliceDoc, bobDoc, server, ...(observerDoc ? [observerDoc] : [])]) {
    expect(everyBlockText(doc.getXmlFragment("prosemirror"))).toEqual(text);
  }
}

test("U1: shared Undo and Redo change only the reader's own typing", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      typeAtEnd(room.alice, 0, "XYZ");
      peerWord(room);
      expectText(room, "AlphaXYZ", "WBravo");

      const binding = ySyncPluginKey.getState(room.alice.state).binding;
      for (const redo of ["Mod-Shift-z", "Mod-y"] as const) {
        expect(pressKey(room.alice, "Mod-z").defaultPrevented).toBe(true);
        expect(binding.beforeTransactionSelection).toBeNull();
        room.sync();
        expectText(room, "Alpha", "WBravo");
        expect(pressKey(room.alice, redo).defaultPrevented).toBe(true);
        expect(binding.beforeTransactionSelection).toBeNull();
        room.sync();
        expectText(room, "AlphaXYZ", "WBravo");
      }
    },
    { ...SHARED_UNDO, observerAccess: "read" }
  );
});

function expectDocument({ alice, bob, aliceDoc, bobDoc, server }: Room, expected: Node): void {
  for (const view of [alice, bob]) expect(view.state.doc.toJSON()).toEqual(expected.toJSON());
  for (const doc of [aliceDoc, bobDoc, server]) {
    expect(expected.type.schema.nodeFromJSON(yDocToProsemirrorJSON(doc)).eq(expected)).toBe(true);
  }
}

function withPeerWord(doc: Node): Node {
  return EditorState.create({ doc }).tr.insertText("W", 1, 1).doc;
}

for (const action of TABLE_ACTIONS) {
  test(`U2: ${action.name} undoes and redoes as one step after the peer's edit`, async () => {
    await withTwoEditors(
      action.markdown,
      (room) => {
        const { alice, sync } = room;
        action.prepare?.(alice);
        sync();
        action.place(alice);
        const before = alice.state.doc;
        expect(managerOf(alice).undoStack).toHaveLength(0);
        expect(action.run(alice)).toBe(true);
        const after = alice.state.doc;
        expect(after.eq(before)).toBe(false);
        expect(managerOf(alice).undoStack).toHaveLength(1);
        sync();
        peerWord(room, 0);
        expectDocument(room, withPeerWord(after));
        expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, withPeerWord(before));
        expect(pressKey(alice, "Mod-Shift-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, withPeerWord(after));
      },
      SHARED_UNDO
    );
  });
}

for (const item of ["delete-row", "delete-column"] as const) {
  test(`U3: undoing ${item} after the peer's edit restores the text and both marks`, async () => {
    await withTwoEditors(
      TABLE_DOCUMENT,
      (room) => {
        const { alice, bob, sync } = room;
        placeInCell(alice, 1, 0);
        const before = alice.state.doc;
        expect(runTableAction(alice, tableContext(alice), item)).toBe(true);
        expect(documentTable(alice.state.doc).textContent).not.toContain("A1 Q1");
        sync();
        peerWord(room, 0);
        expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, withPeerWord(before));
        for (const view of [alice, bob]) {
          const restored = documentTable(view.state.doc).child(1).child(0);
          expect(restored.textContent).toBe("A1 Q1");
          expect(
            restored
              .child(0)
              .children.flatMap((inline) =>
                inline.marks.map((mark) => [mark.type.name, mark.attrs.id])
              )
          ).toEqual([
            ["proofComment", "comment-a1"],
            ["dispatchAsk", "ask-a1"],
          ]);
        }
      },
      SHARED_UNDO
    );
  });
}

for (const landed of [false, true]) {
  test(`${landed ? "U5" : "U4"}: undo after the peer's edit and redo the ${landed ? "stored" : "pending"} picture`, async () => {
    await withTwoEditors(
      DOCUMENT,
      (room) => {
        const { alice, aliceHandle, sync } = room;
        const stored = "dispatch://EXAMPLE-1/artifact/shot-png@v1";
        const line = `![shot.png](${stored})`;
        const addresses: string[] = [];
        aliceHandle.setInsertHost({
          receiveFiles(insertions) {
            addresses.push(...insertions.map(({ picture }) => picture.address));
          },
        });
        const at = endOfParagraph(alice.state.doc, 0);
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, at)));
        const before = alice.state.doc;
        const clipboardData = new window.DataTransfer();
        clipboardData.items.add(new window.File(["png"], "shot.png", { type: "image/png" }));
        alice.dispatchEvent(
          new window.ClipboardEvent("paste", { clipboardData, cancelable: true })
        );
        expect(addresses).toHaveLength(1);
        const [pending] = addresses;
        expect(isPendingPictureAddress(pending)).toBe(true);
        if (landed) expect(aliceHandle.resolvePendingPicture(pending, line)).toBe(true);
        expect(managerOf(alice).undoStack).toHaveLength(1);
        const after = alice.state.doc;
        sync();
        peerWord(room);
        const withWord = (doc: Node) =>
          EditorState.create({ doc }).tr.insertText("W", endOfParagraph(doc, 1) - "Bravo".length)
            .doc;
        expectDocument(room, withWord(after));
        expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, withWord(before));
        if (!landed) expect(aliceHandle.resolvePendingPicture(pending, line)).toBe(false);
        expect(pressKey(alice, "Mod-Shift-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, withWord(after));
        expect(alice.state.doc.nodeAt(at)?.attrs).toEqual({
          src: landed ? stored : pending,
          alt: "shot.png",
          title: "",
        });
        expect(addresses).toHaveLength(1);
      },
      SHARED_UNDO
    );
  });
}

test("U6: two table actions and immediate typing undo in three separate steps", async () => {
  await withTwoEditors(
    TABLE_DOCUMENT,
    (room) => {
      const { alice, sync } = room;
      const before = alice.state.doc;
      const actions = TABLE_ACTIONS.filter(
        ({ name }) => name === "add-row-below" || name === "add-column-right"
      );
      const then = [before];
      for (const action of actions) {
        action.place(alice);
        expect(action.run(alice)).toBe(true);
        then.push(alice.state.doc);
      }
      alice.dispatch(alice.state.tr.insertText("X"));
      expect(managerOf(alice).undoStack).toHaveLength(3);
      for (const expected of then.reverse()) {
        expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
        sync();
        expectDocument(room, expected);
      }
    },
    SHARED_UNDO
  );
});

/** The position `offset` characters into the first textblock of `doc` whose text starts with `text`. */
function inTextblock(doc: Node, text: string, offset: number): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (node.isTextblock && node.textContent.startsWith(text)) found = pos + 1 + offset;
    return !node.isTextblock;
  });
  if (found === undefined) throw new Error(`no textblock starts with ${text}`);
  return found;
}

for (const [undo, options] of [
  ["shared", SHARED_UNDO],
  ["local", LOCAL_UNDO],
] as const) {
  // The table's body row lacks a cell, so the first part's edit, the first local edit of the
  // table, appends the repair that fills it and moves the text after the table.
  test(`U21: an edit's parts land where a repair the first appended moved the text after it, and one ${undo} Undo takes them back`, async () => {
    await withTwoEditors(
      "| H1 | H2 |\n| --- | --- |\n| a |\n\nafter text",
      (room) => {
        const { alice, sync } = room;
        const texts = () => alice.state.doc.content.content.map((node) => node.textContent);
        const before = texts();
        dispatchPartsAsOwnUndoStep(alice, [
          (state) => state.tr.insertText("X", inTextblock(state.doc, "H1", 2)),
          (state) => state.tr.insertText("Y", inTextblock(state.doc, "after", 5)),
        ]);
        sync();
        expect(texts()).toEqual(["H1XH2a", "afterY text"]);
        expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
        sync();
        expect(texts()).toEqual(before);
      },
      options
    );
  });
}

test("U22: an edit's parts make one shared Undo step however far apart they run", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      const { alice, sync } = room;
      const texts = () => alice.state.doc.content.content.map((node) => node.textContent);
      const before = texts();
      try {
        dispatchPartsAsOwnUndoStep(alice, [
          (state) => state.tr.insertText("X", endOfParagraph(state.doc, 0)),
          (state) => {
            // Past the shared history's 500 ms capture window.
            setSystemTime(new Date(Date.now() + 5_000));
            return state.tr.insertText("Y", endOfParagraph(state.doc, 1));
          },
        ]);
      } finally {
        setSystemTime();
      }
      sync();
      expect(texts()).toEqual(["AlphaX", "BravoY"]);
      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expect(texts()).toEqual(before);
    },
    SHARED_UNDO
  );
});

test("U23: an edit with a part that cannot be built writes none of its parts, and answers that what it writes into is gone", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      const { alice, sync } = room;
      const texts = () => alice.state.doc.content.content.map((node) => node.textContent);
      const before = texts();
      const refused = dispatchPartsAsOwnUndoStep(alice, [
        (state) => state.tr.insertText("X", endOfParagraph(state.doc, 0)),
        () => {
          throw new PartTargetGone("its block is gone");
        },
      ]);
      sync();
      expect({ refused, texts: texts() }).toEqual({ refused: "target gone", texts: before });
    },
    SHARED_UNDO
  );
});

test("U7: a second Mod+Z on the emptied shared stack is taken and leaves ProseMirror history alone", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      const { alice, sync } = room;
      typeAtEnd(alice, 0, "XYZ");
      peerWord(room);
      expect(undoDepth(alice.state)).toBe(1);

      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expectText(room, "Alpha", "WBravo");
      expect(managerOf(alice).undoStack).toHaveLength(0);
      expect(undoDepth(alice.state)).toBe(1);

      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expectText(room, "Alpha", "WBravo");
      // A shared editor never falls back to ProseMirror history (./shared-undo.ts).
      expect(undoDepth(alice.state)).toBe(1);
    },
    SHARED_UNDO
  );
});

test("U8: beforeinput takes shared Undo and Redo and prevents the browser's edit", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      typeAtEnd(room.alice, 0, "XYZ");
      peerWord(room);
      expect(beforeInput(room.alice, "historyUndo").defaultPrevented).toBe(true);
      room.sync();
      expectText(room, "Alpha", "WBravo");
      expect(beforeInput(room.alice, "historyRedo").defaultPrevented).toBe(true);
      room.sync();
      expectText(room, "AlphaXYZ", "WBravo");
    },
    SHARED_UNDO
  );
});

test("U8: neither beforeinput nor Mod+Z edits a view given comment-only access", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      const { alice, aliceHandle, sync } = room;
      typeAtEnd(alice, 0, "XYZ");
      peerWord(room);
      const manager = managerOf(alice);
      expect(manager.undoStack).toHaveLength(1);
      const [step] = manager.undoStack;

      aliceHandle.setAccess("comment");
      expect(alice.editable).toBe(false);
      expect(beforeInput(alice, "historyUndo").defaultPrevented).toBe(false);
      expect(beforeInput(alice, "historyRedo").defaultPrevented).toBe(false);
      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(false);
      sync();
      expectText(room, "AlphaXYZ", "WBravo");
      expect(manager.undoStack).toEqual([step]);
      expect(manager.redoStack).toHaveLength(0);
    },
    SHARED_UNDO
  );
});

test("U9: the default Undo and Redo still use ProseMirror history", async () => {
  await withMarksEditor("Alpha", ({ depths, press: key, view }) => {
    typeAtEnd(view, 0, "Z");
    // A local editor's Yjs manager captures nothing (`connectWithLocalUndo`).
    expect(depths()).toEqual({ history: 1, yjs: 0 });
    key("Mod-z");
    expect(view.state.doc.textContent).toBe("Alpha");
    expect(depths().history).toBe(0);
    key("Mod-Shift-z");
    expect(view.state.doc.textContent).toBe("AlphaZ");
    expect(depths().history).toBe(1);
  });
});

test("U10: before the binding connects, shared Undo declines and ProseMirror handles the key", async () => {
  await withMarksEditor("Alpha", () => {}, {
    beforeBuild(view) {
      expect(yUndoPluginKey.getState(view.state)).toBeUndefined();
      view.dispatch(view.state.tr.insertText("Z"));
      expect(undoDepth(view.state)).toBe(1);
      // The direct `keydown` that `withSharedUndoKeys` adds declines: no shared manager yet.
      expect(view.props.handleDOMEvents?.keydown?.(view, keyEvent("Mod-z"))).toBe(false);
      expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
      expect(view.state.doc.textContent).toBe("");
      expect(undoDepth(view.state)).toBe(0);
    },
    undo: "shared",
  });
});

test("U11: the manager records through two reconfigures and stops recording on destroy", async () => {
  await withTwoEditors(
    DOCUMENT,
    async (room) => {
      const { alice, aliceDoc, aliceHandle, sync } = room;
      typeAtEnd(alice, 0, "XYZ");
      const manager = managerOf(alice);
      expect(manager.undoStack).toHaveLength(1);
      if (!(manager instanceof EditorUndoManager)) {
        throw new Error("the editor did not install its own UndoManager");
      }
      manager.closeStep();
      for (let attempt = 0; attempt < 2; attempt += 1) {
        alice.updateState(
          alice.state.reconfigure({ plugins: [...alice.state.plugins, new Plugin({})] })
        );
        expect(managerOf(alice)).toBe(manager);
        expect(manager.undoStack).toHaveLength(1);
      }
      typeAtEnd(alice, 0, "QQ");
      expect(manager.undoStack).toHaveLength(2);
      peerWord(room);

      pressKey(alice, "Mod-z");
      sync();
      expectText(room, "AlphaXYZ", "WBravo");
      pressKey(alice, "Mod-z");
      sync();
      expectText(room, "Alpha", "WBravo");
      expect(manager.undoStack).toHaveLength(0);

      await aliceHandle.destroy();
      const first = aliceDoc.getXmlFragment("prosemirror").get(0);
      if (!(first instanceof Y.XmlElement)) throw new Error("the first paragraph is missing");
      const text = first.get(0);
      if (!(text instanceof Y.XmlText)) throw new Error("the first paragraph has no text");
      aliceDoc.transact(() => text.insert(text.length, "Z"), ySyncPluginKey);
      expect(everyBlockText(aliceDoc.getXmlFragment("prosemirror"))).toEqual(["AlphaZ", "WBravo"]);
      expect(manager.undoStack).toHaveLength(0);
    },
    { undo: "shared" }
  );
});

test("U12: shared Undo takes the key before the guard of an ask with two option lists", async () => {
  const markdown = "Intro\n\n:::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::\n";
  await withTwoEditors(
    markdown,
    (room) => {
      const { alice, bobDoc, sync } = room;
      const ask = bobDoc.getXmlFragment("prosemirror").get(1);
      if (!(ask instanceof Y.XmlElement) || ask.nodeName !== "ask") throw new Error("no ask");
      let option: Y.XmlElement | Y.XmlText = new Y.XmlText("Option B");
      for (const name of ["paragraph", "list_item", "bullet_list"]) {
        const node = new Y.XmlElement(name);
        node.setAttribute(BLOCK_ID_ATTR, crypto.randomUUID());
        node.insert(0, [option]);
        option = node;
      }
      ask.push([option]);
      sync();
      const putCaret = (text: string, offset: number) => {
        let at: number | undefined;
        alice.state.doc.descendants((node, pos) => {
          if (node.isTextblock && node.textContent === text) at = pos + 1 + offset;
        });
        if (at === undefined) throw new Error(`no paragraph reads ${text}`);
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, at)));
      };
      putCaret("Option B", "Option ".length);
      alice.dispatch(alice.state.tr.insertText("x"));
      peerWord(room, 0);
      expectText(room, "WIntro", "Which one?Option AAfterOption xB");
      putCaret("Which one?", 2);
      expect(undoDepth(alice.state)).toBe(1);
      pressKey(alice, "Mod-z");
      sync();
      expectText(room, "WIntro", "Which one?Option AAfterOption B");
      expect(undoDepth(alice.state)).toBe(1);
      putCaret("Which one?", 2);
      pressKey(alice, "Mod-Shift-z");
      sync();
      expectText(room, "WIntro", "Which one?Option AAfterOption xB");
    },
    { ...SHARED_UNDO, blockSchema }
  );
});

for (const batchMarker of [true, false]) {
  test(`U13: Enter that stamps a block id ${batchMarker ? "records one step" : "records no step without the batch plugin"}`, async () => {
    await withTwoEditors(
      "Alpha Bravo\n\nPeer",
      (room) => {
        const { alice, sync } = room;
        if (!batchMarker) {
          const plugin = sharedUndoBatchPlugin.plugin().spec.key?.get(alice.state);
          if (!plugin) throw new Error("the split control has no batch plugin to remove");
          alice.updateState(
            alice.state.reconfigure({ plugins: alice.state.plugins.filter((p) => p !== plugin) })
          );
        }
        const originalId = blockIdOf(alice.state.doc.child(0));
        expect(originalId).not.toBeNull();
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, 6)));
        expect(pressKey(alice, "Enter").defaultPrevented).toBe(true);
        expect(blockIdOf(alice.state.doc.child(1))).not.toBeNull();
        expect(blockIdOf(alice.state.doc.child(1))).not.toBe(originalId);
        expect(managerOf(alice).undoStack).toHaveLength(batchMarker ? 1 : 0);
        sync();
        peerWord(room, 2);
        expectText(room, "Alpha", " Bravo", "WPeer");
        pressKey(alice, "Mod-z");
        sync();
        if (!batchMarker) {
          expectText(room, "Alpha", " Bravo", "WPeer");
          return;
        }
        expectText(room, "Alpha Bravo", "WPeer");
        expect(blockIdOf(alice.state.doc.child(0))).toBe(originalId);
        expect(blockIdOf(room.bob.state.doc.child(0))).toBe(originalId);
        pressKey(alice, "Mod-Shift-z");
        sync();
        expectText(room, "Alpha", " Bravo", "WPeer");
      },
      SHARED_UNDO
    );
  });
}

for (const captureHeadingWord of [true, false]) {
  test(`U14: three letters typed in a heading record ${captureHeadingWord ? "one step" : "three steps with the stock stopCapturing"}`, async () => {
    await withTwoEditors(
      "## Intro\n\nBravo",
      (room) => {
        const { alice, bob, sync } = room;
        const manager = managerOf(alice);
        if (!captureHeadingWord) manager.stopCapturing = Y.UndoManager.prototype.stopCapturing;
        const at = endOfParagraph(alice.state.doc, 0);
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, at)));
        const originalHeadingId = alice.state.doc.child(0).attrs.id;
        expect(originalHeadingId).toBe("intro");
        for (const letter of "Two") typeText(alice, letter);
        expect(alice.state.doc.child(0).attrs.id).toBe("introtwo");
        expect(manager.undoStack).toHaveLength(captureHeadingWord ? 1 : 3);
        if (!captureHeadingWord) return;
        peerWord(room);
        expectText(room, "IntroTwo", "WBravo");
        pressKey(alice, "Mod-z");
        sync();
        expectText(room, "Intro", "WBravo");
        for (const view of [alice, bob])
          expect(view.state.doc.child(0).attrs.id).toBe(originalHeadingId);
        pressKey(alice, "Mod-Shift-z");
        sync();
        expectText(room, "IntroTwo", "WBravo");
      },
      SHARED_UNDO
    );
  });
}

test("U15: Undo during the first build batch is shared, and Redo after the adoption takes it from the shared stack", async () => {
  let building: EditorView | undefined;
  await withMarksEditor(
    paragraphs(BLOCKS),
    ({ view, ydoc }) => {
      expect(view.state.doc.childCount).toBe(BLOCKS);
      const manager = managerOf(view);
      expect(manager.undoStack).toHaveLength(0);
      // The shared manager took the first batch's Undo, so its Redo is on the shared stack, and
      // ProseMirror history has none.
      expect(manager.redoStack).toHaveLength(1);
      expect(redoDepth(view.state)).toBe(0);
      expect(pressKey(view, "Mod-Shift-z").defaultPrevented).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe(`${paragraph(0)}XYZ`);
      expect(everyBlockText(ydoc.getXmlFragment("prosemirror"))[0]).toBe(`${paragraph(0)}XYZ`);
      expect(manager).toBeInstanceOf(EditorUndoManager);
    },
    {
      undo: "shared",
      beforeBuild(view) {
        building = view;
      },
      async betweenBatches(done) {
        await endOfTask();
        if (done !== 1) return;
        if (!building) throw new Error("the build never handed over its view");
        expect(building.state.doc.childCount).toBeGreaterThan(0);
        expect(building.state.doc.childCount).toBeLessThan(BLOCKS);
        expect(yUndoPluginKey.getState(building.state)).toBeUndefined();
        typeAtEnd(building, 0, "XYZ");
        expect(building.state.doc.child(0).textContent).toBe(`${paragraph(0)}XYZ`);
        expect(pressKey(building, "Mod-z").defaultPrevented).toBe(true);
        expect(building.state.doc.child(0).textContent).toBe(paragraph(0));
      },
    }
  );
});

test("U16: Undo puts the caret where the step it takes back saved it, past a step a peer emptied", async () => {
  await withTwoEditors(
    "Alpha\n\nBravo\n\nCharlie",
    (room) => {
      const { alice, bob, sync } = room;
      const manager = managerOf(alice) as EditorUndoManager;
      const place = (index: number, offset: number) => {
        const start =
          endOfParagraph(alice.state.doc, index) - alice.state.doc.child(index).content.size;
        alice.dispatch(
          alice.state.tr.setSelection(TextSelection.create(alice.state.doc, start + offset))
        );
      };
      place(0, 1);
      alice.dispatch(alice.state.tr.insertText("X"));
      manager.closeStep();
      place(1, 2);
      alice.dispatch(alice.state.tr.insertText("Y"));
      manager.closeStep();
      sync();
      // The peer deletes the Y, so Undo skips that step and takes back the X.
      const y = endOfParagraph(bob.state.doc, 1) - "Yavo".length;
      bob.dispatch(bob.state.tr.delete(y, y + 1));
      sync();
      place(2, 3);
      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expectText(room, "Alpha", "Bravo", "Charlie");
      expect(alice.state.selection.$anchor.parent.textContent).toBe("Alpha");
      expect(alice.state.selection.$anchor.parentOffset).toBe(1);
    },
    SHARED_UNDO
  );
});

for (const kind of LIST_KINDS) {
  for (const row of LIST_KEYS) {
    test(`U17: shared Undo and Redo of ${row.name} in a ${kind} list put the caret where the key found and left it`, async () => {
      await withTwoEditors(
        row.lists[kind],
        ({ alice, bob, sync }) => {
          checkListKeyCarets(
            alice,
            (chord) => {
              expect(pressKey(alice, chord).defaultPrevented).toBe(true);
              sync();
            },
            row
          );
          expect(bob.state.doc.toJSON()).toEqual(alice.state.doc.toJSON());
        },
        SHARED_UNDO
      );
    });
  }
}

test("U18: Redo of typing leaves the caret after the redone text", async () => {
  await withTwoEditors(
    "Alpha Bravo",
    ({ alice, sync }) => {
      const caret = () => [
        alice.state.selection.$anchor.parent.textContent,
        alice.state.selection.$anchor.parentOffset,
      ];
      // Alice types XY before "vo", at offset 9, in one step.
      const at = endOfParagraph(alice.state.doc, 0) - "vo".length;
      alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, at)));
      alice.dispatch(alice.state.tr.insertText("XY"));
      expect(caret()).toEqual(["Alpha BraXYvo", 11]);
      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expect(caret()).toEqual(["Alpha Bravo", 9]);
      // Setting the caret its step saved, as a list key's Redo does, would put it at offset 13.
      expect(pressKey(alice, "Mod-Shift-z").defaultPrevented).toBe(true);
      sync();
      expect(caret()).toEqual(["Alpha BraXYvo", 11]);
    },
    SHARED_UNDO
  );
});

test("U19: a list key while the first batches build is a shared step of its own, and Redo after the adoption puts it back", async () => {
  let building: EditorView | undefined;
  // The items after "XYZ" is typed at the end of Target, and after Tab nests Target under Parent.
  const typed: Item[] = [
    ["Parent", null],
    ["TargetXYZ", null],
  ];
  const keyed: Item[] = [
    ["Parent", null],
    ["TargetXYZ", "Parent"],
  ];
  const shared = (view: EditorView, ydoc: Y.Doc) =>
    itemsOf(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)));
  await withMarksEditor(
    `- Parent\n- Target\n\n${paragraphs(BLOCKS - 1)}`,
    ({ view, ydoc }) => {
      const manager = managerOf(view);
      expect(manager).toBeInstanceOf(EditorUndoManager);
      expect(itemsOf(view.state.doc)).toEqual(typed);
      expect(manager.undoStack).toHaveLength(1);
      expect(manager.redoStack).toHaveLength(1);
      expect(pressKey(view, "Mod-Shift-z").defaultPrevented).toBe(true);
      expect(itemsOf(view.state.doc)).toEqual(keyed);
      expect(shared(view, ydoc)).toEqual(keyed);
      // One Undo takes back the Tab alone, and the next one the typing before it.
      expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
      expect(shared(view, ydoc)).toEqual(typed);
      expect(pressKey(view, "Mod-z").defaultPrevented).toBe(true);
      expect(shared(view, ydoc)).toEqual([
        ["Parent", null],
        ["Target", null],
      ]);
    },
    {
      undo: "shared",
      beforeBuild(view) {
        building = view;
      },
      async betweenBatches(done) {
        await endOfTask();
        if (done !== 1) return;
        if (!building) throw new Error("the build never handed over its view");
        expect(building.state.doc.childCount).toBeLessThan(BLOCKS);
        // The shared manager is live, and the editor has no binding yet.
        expect(yUndoPluginKey.getState(building.state)).toBeUndefined();
        expect(ySyncPluginKey.getState(building.state)).toBeUndefined();
        let end = -1;
        building.state.doc.descendants((node, pos) => {
          if (node.isTextblock && node.textContent === "Target") end = pos + 1 + node.content.size;
        });
        building.dom.focus();
        building.dispatch(
          building.state.tr.setSelection(TextSelection.create(building.state.doc, end))
        );
        building.dispatch(building.state.tr.insertText("XYZ"));
        expect(pressKey(building, "Tab").defaultPrevented).toBe(true);
        expect(itemsOf(building.state.doc)).toEqual(keyed);
        expect(pressKey(building, "Mod-z").defaultPrevented).toBe(true);
        expect(itemsOf(building.state.doc)).toEqual(typed);
      },
    }
  );
});

/** Each list item's number and list type, in document order. */
function itemNumbers(doc: Node): string[] {
  const numbers: string[] = [];
  doc.descendants((node) => {
    if (node.type.name === "list_item") numbers.push(`${node.attrs.label} ${node.attrs.listType}`);
  });
  return numbers;
}

test("U20: a caret move numbers a numbered list in the editors and the shared document, as no step: it changes no markdown and takes no Redo", async () => {
  await withTwoEditors(
    "## Acceptance\n\n1. The migration ships.\n2. The error rate stays flat.",
    (room) => {
      const { alice, aliceDoc, aliceHandle, bob, bobDoc, bobHandle, server, sync } = room;
      const manager = managerOf(alice);
      const shared = (doc: Y.Doc) =>
        itemNumbers(alice.state.schema.nodeFromJSON(yDocToProsemirrorJSON(doc)));
      const markdown = aliceHandle.getMarkdown();
      // The room's document holds the items unnumbered, as the headless engine wrote them.
      const unnumbered = ["• bullet", "• bullet"];
      expect(itemNumbers(alice.state.doc)).toEqual(unnumbered);
      for (const doc of [aliceDoc, bobDoc, server]) expect(shared(doc)).toEqual(unnumbered);
      // A caret move as an arrow key makes it: a selection alone, with no meta.
      const moveCaretTo = (words: string) => {
        let at = -1;
        alice.state.doc.descendants((node, pos) => {
          if (node.isTextblock && node.textContent === words) at = pos + 1;
        });
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, at)));
      };
      moveCaretTo("The error rate stays flat.");
      const numbered = ["1. ordered", "2. ordered"];
      expect(itemNumbers(alice.state.doc)).toEqual(numbered);
      expect(shared(aliceDoc)).toEqual(numbered);
      expect(manager.undoStack).toHaveLength(0);
      sync();
      expect(itemNumbers(bob.state.doc)).toEqual(numbered);
      for (const doc of [bobDoc, server]) expect(shared(doc)).toEqual(numbered);
      for (const handle of [aliceHandle, bobHandle]) expect(handle.getMarkdown()).toBe(markdown);
      // The next typing is one step, whose Undo leaves the numbers.
      typeText(alice, "X");
      expect(manager.undoStack).toHaveLength(1);
      expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
      sync();
      expectText(room, "Acceptance", "The migration ships.The error rate stays flat.");
      for (const doc of [aliceDoc, bobDoc, server]) expect(shared(doc)).toEqual(numbered);
      // A writer outside the editors, as Dispatch's server is, adds an item unnumbered. The next
      // caret move numbers it, and that write is no step, so the Redo stays.
      const list = server.getXmlFragment("prosemirror").get(1);
      if (!(list instanceof Y.XmlElement) || list.nodeName !== "ordered_list") {
        throw new Error("the room's document holds no numbered list");
      }
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.setAttribute(BLOCK_ID_ATTR, crypto.randomUUID());
      paragraph.insert(0, [new Y.XmlText("The dashboard stays green.")]);
      const item = new Y.XmlElement("list_item");
      item.setAttribute(BLOCK_ID_ATTR, crypto.randomUUID());
      item.insert(0, [paragraph]);
      list.push([item]);
      sync();
      expect(itemNumbers(alice.state.doc)).toEqual([...numbered, "• bullet"]);
      moveCaretTo("The migration ships.");
      const renumbered = [...numbered, "3. ordered"];
      expect(itemNumbers(alice.state.doc)).toEqual(renumbered);
      expect(shared(aliceDoc)).toEqual(renumbered);
      expect(manager.undoStack).toHaveLength(0);
      expect(manager.redoStack).toHaveLength(1);
      expect(pressKey(alice, "Mod-Shift-z").defaultPrevented).toBe(true);
      sync();
      expectText(
        room,
        "Acceptance",
        "The migration ships.XThe error rate stays flat.The dashboard stays green."
      );
      for (const doc of [aliceDoc, bobDoc, server]) expect(shared(doc)).toEqual(renumbered);
    },
    SHARED_UNDO
  );
});
