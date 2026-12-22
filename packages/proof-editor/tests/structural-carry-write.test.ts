/**
 * The structural carry's write on the page (src/structural-carry-plugin.ts), on real editors in
 * the room of tests/carry-test-room.ts: what it leaves unwritten where the editor's view missed a
 * remote change, what it writes where the view leads its binding, and where the editor refuses
 * one plan of those a microtask writes together.
 */

import { expect, spyOn, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { endOfTask } from "../src/progressive-build";
import { STRUCTURAL_CARRY_TR_META } from "../src/structural-carry-parts";
import {
  elementById,
  nodeById,
  positionIn,
  textblockId,
  textOf,
  writeAsBinding,
} from "./carry-documents";
import { caretAt, typesAs, withRoom } from "./carry-test-room";
import { pressKey } from "./marks-editor";

/** Each paragraph of `doc`, indented two spaces for each list item that holds it, in order. */
function outline(doc: Y.Doc): string[] {
  const lines: string[] = [];
  const walk = (parent: Y.XmlFragment | Y.XmlElement, depth: number): void => {
    for (const child of parent.toArray()) {
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.nodeName === "paragraph") lines.push(`${"  ".repeat(depth)}${textOf(child)}`);
      walk(child, child.nodeName === "list_item" ? depth + 1 : depth);
    }
  };
  walk(doc.getXmlFragment("prosemirror"), 0);
  return lines;
}

/** The lines of `calls`, a spy's calls of `console.warn`, that the structural carry wrote. */
function carryWarnings(calls: readonly unknown[][]): string[] {
  return calls.map(([line]) => String(line)).filter((line) => line.startsWith("structural carry:"));
}

/** The line the carry warns where the page's view missed the redraw of a remote change. */
const MISSED_REDRAW =
  "structural carry: dropped carried content: the editor's view missed the redraw of a remote change, and a write would put the stale view back over it";

test("writes nothing while its view misses the redraw of a remote change, as y-prosemirror leaves the view where restoring the page's node selection throws: in alpha and bravo, Bob types KEPT at the end of bravo, which Alice does not get, and selects bravo's item as a node; Alice Tabs bravo, whose redraw on his page throws: the Tab stands on every page, KEPT reads nowhere, and his page warns one line", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  const read: unknown[] = [];
  try {
    await withRoom("- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "bravo");
      typesAs(bob.view, unitId, 5, "KEPT", "human:bob");
      const { doc } = bob.view.state;
      const item = doc.resolve(nodeById(doc, unitId).pos).before();
      bob.view.dispatch(bob.view.state.tr.setSelection(NodeSelection.create(doc, item)));
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      expect(() => room.send(alice)).toThrow();
      await endOfTask();
      await room.settle();
      read.push(...[...room.pages.map((page) => page.doc), room.server].map(outline));
    });
    read.push(carryWarnings(warn.mock.calls));
  } finally {
    warn.mockRestore();
  }
  const tabbed = ["  alpha", "    bravo"];
  expect(read).toEqual([tabbed, tabbed, tabbed, [MISSED_REDRAW]]);
});

test("writes nothing while its view misses the redraw of a later remote change of the same task, which a write into another block would undo: in alpha, bravo, charlie and delta, Bob types KEPT at the end of bravo, which Alice does not get, and selects delta's item as a node; Alice Tabs bravo, then delta, which reach him as two frames in one task: the first plans the carry of KEPT, and the second's redraw on his page throws; both Tabs stand on every page, KEPT reads nowhere, and his page warns one line", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  const read: unknown[] = [];
  try {
    await withRoom("- alpha\n- bravo\n- charlie\n- delta\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const [bravo, delta] = ["bravo", "delta"].map((text) =>
        textblockId(bob.view.state.doc, text)
      );
      typesAs(bob.view, bravo, 5, "KEPT", "human:bob");
      const { doc } = bob.view.state;
      const item = doc.resolve(nodeById(doc, delta).pos).before();
      bob.view.dispatch(bob.view.state.tr.setSelection(NodeSelection.create(doc, item)));
      for (const unitId of [bravo, delta]) {
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      }
      expect(() => room.send(alice)).toThrow();
      await endOfTask();
      await room.settle();
      read.push(...[...room.pages.map((page) => page.doc), room.server].map(outline));
    });
    read.push(carryWarnings(warn.mock.calls));
  } finally {
    warn.mockRestore();
  }
  const tabbed = ["  alpha", "    bravo", "  charlie", "    delta"];
  expect(read).toEqual([tabbed, tabbed, tabbed, [MISSED_REDRAW]]);
});

test("writes its carry while a heading's derived id waits in its view: under a heading Plan, in alpha and bravo, Bob types KEPT at the end of bravo, which Alice does not get; Alice Tabs bravo, and a writer that derives no heading id, as the server, renames Plan to Plans in the same frame, so the redraw on his page gives the heading its new id where y-prosemirror does not write it: KEPT reads in the tabbed bravo on every page, and his page warns nothing", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  const read: unknown[] = [];
  try {
    await withRoom("# Plan\n\n- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const [heading, bravo] = ["Plan", "bravo"].map((text) =>
        textblockId(bob.view.state.doc, text)
      );
      typesAs(bob.view, bravo, 5, "KEPT", "human:bob");
      caretAt(alice.view, positionIn(alice.view.state.doc, bravo));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      writeAsBinding(
        alice.doc,
        alice.view.state.schema,
        (state) => state.tr.insertText("s", positionIn(state.doc, heading)).doc
      );
      room.send(alice, true);
      read.push({
        shown: nodeById(bob.view.state.doc, heading).node.attrs.id,
        written: elementById(bob.doc, heading).getAttribute("id"),
      });
      await endOfTask();
      await room.settle();
      read.push(...[...room.pages.map((page) => page.doc), room.server].map(outline));
    });
    read.push(carryWarnings(warn.mock.calls));
  } finally {
    warn.mockRestore();
  }
  const carried = ["  alpha", "    bravoKEPT"];
  expect(read).toEqual([{ shown: "plans", written: "plan" }, carried, carried, carried, []]);
});

/** The rows of the first table `view` shows and of the first table `doc` holds. */
function tableRows(view: EditorView, doc: Y.Doc): { shown: number; written: number } {
  let shown = 0;
  view.state.doc.descendants((node) => {
    if (node.type.name === "table" && shown === 0) shown = node.childCount;
    return shown === 0;
  });
  const table = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .find((child) => child instanceof Y.XmlElement && child.nodeName === "table");
  return { shown, written: table instanceof Y.XmlElement ? table.length : 0 };
}

test("writes its carry while a table repair of a later remote change of the same task waits in its view: in alpha, bravo and a table with one body row, Bob types KEPT at the end of bravo, which Alice does not get; Alice Tabs bravo, then a writer that repairs no table, as the server, deletes the body row, which reach him as two frames in one task; the redraw of the second appends a body row on his page, whose write waits for a microtask queued after the carry's: KEPT reads in the tabbed bravo on every page, and his page warns nothing", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  const read: unknown[] = [];
  try {
    await withRoom(
      "- alpha\n- bravo\n\n| H1 | H2 |\n| --- | --- |\n| a | b |\n",
      { relay: "sender" },
      async (room) => {
        const { alice, bob } = room;
        const bravo = textblockId(bob.view.state.doc, "bravo");
        typesAs(bob.view, bravo, 5, "KEPT", "human:bob");
        caretAt(alice.view, positionIn(alice.view.state.doc, bravo));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        writeAsBinding(alice.doc, alice.view.state.schema, (state) => {
          const { content } = state.doc;
          const index = content.content.findIndex((node) => node.type.name === "table");
          const table = content.child(index);
          // `create`, unlike a transaction's delete, leaves the table without the body row that
          // its content expression asks for, as such a writer leaves it.
          const headerOnly = table.type.create(table.attrs, table.firstChild);
          return state.doc.copy(content.replaceChild(index, headerOnly));
        });
        room.send(alice);
        read.push(tableRows(bob.view, bob.doc));
        await endOfTask();
        await room.settle();
        read.push(
          [...room.pages.map((page) => page.doc), room.server].map((doc) =>
            textOf(elementById(doc, bravo))
          )
        );
      }
    );
    read.push(carryWarnings(warn.mock.calls));
  } finally {
    warn.mockRestore();
  }
  expect(read).toEqual([{ shown: 2, written: 1 }, ["bravoKEPT", "bravoKEPT", "bravoKEPT"], []]);
});

/** A filter that refuses every carried write that changes the text of the block with `blockId`. */
function refusesCarryInto(blockId: string): Plugin {
  const text = (doc: Node) => nodeById(doc, blockId).node.textContent;
  return new Plugin({
    filterTransaction: (tr) =>
      tr.getMeta(STRUCTURAL_CARRY_TR_META) !== true || text(tr.before) === text(tr.doc),
  });
}

test("drops alone a plan the editor refuses, and writes the others of its microtask as one Undo step: in first, one, two and three, Bob types X, Y and Z at the ends of one, two and three, which Alice does not get, and a filter on his page refuses every carried write into two; Alice Tabs one, two and three, which reach him together: his carry writes X and Z and drops Y with one line naming the filter, and one Undo takes X and Z back", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  const read: unknown[] = [];
  try {
    await withRoom(
      "- first\n- one\n- two\n- three\n",
      { relay: "sender", undo: "shared" },
      async (room) => {
        const { alice, bob } = room;
        const texts = ["one", "two", "three"];
        const ids = texts.map((text) => textblockId(bob.view.state.doc, text));
        for (const [index, unitId] of ids.entries()) {
          typesAs(bob.view, unitId, texts[index].length, "XYZ"[index], "human:bob");
        }
        bob.view.updateState(
          bob.view.state.reconfigure({
            plugins: [...bob.view.state.plugins, refusesCarryInto(ids[1])],
          })
        );
        for (const unitId of ids) {
          caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
          expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
        }
        room.send(alice);
        await endOfTask();
        await room.settle();
        const unitTexts = () =>
          ids.map((unitId) => nodeById(bob.view.state.doc, unitId).node.textContent);
        read.push(unitTexts());
        expect(pressKey(bob.view, "Mod-z").defaultPrevented).toBe(true);
        await room.settle();
        read.push(unitTexts());
      }
    );
    read.push(carryWarnings(warn.mock.calls));
  } finally {
    warn.mockRestore();
  }
  expect(read).toEqual([
    ["oneX", "two", "threeZ"],
    ["one", "two", "three"],
    ["structural carry: dropped carried content the editor refused: a filter refused it"],
  ]);
});
