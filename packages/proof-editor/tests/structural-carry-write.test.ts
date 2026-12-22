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
import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { endOfTask } from "../src/progressive-build";
import { STRUCTURAL_CARRY_TR_META } from "../src/structural-carry-parts";
import {
  elementById,
  itemOf,
  nodeById,
  positionIn,
  textblockId,
  textOf,
  writeAsBinding,
} from "./carry-documents";
import { caretAt, type Room, typesAs, withRoom } from "./carry-test-room";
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

/** The outline of each page's document, then the server's. */
function outlines(room: Room): string[][] {
  return [...room.pages.map((page) => page.doc), room.server].map(outline);
}

/** Runs `run` with `console.warn` silenced, and answers the lines the structural carry warned. */
async function carryWarnings(run: () => Promise<void>): Promise<string[]> {
  const warn = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await run();
    return warn.mock.calls
      .map(([line]) => String(line))
      .filter((line) => line.startsWith("structural carry:"));
  } finally {
    warn.mockRestore();
  }
}

/** The line the carry warns where the page's view missed the redraw of a remote change. */
const MISSED_REDRAW =
  "structural carry: dropped carried content: the editor's view missed the redraw of a remote change, and a write would put the stale view back over it";

/** Selects, in `view`, the list item that holds the textblock with `blockId`, as a node. */
function selectItemOf(view: EditorView, blockId: string): void {
  const { doc } = view.state;
  const item = doc.resolve(nodeById(doc, blockId).pos).before();
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(doc, item)));
}

test("writes nothing while its view misses the redraw of a remote change, as y-prosemirror leaves the view where restoring the page's node selection throws: in alpha and bravo, Bob types KEPT at the end of bravo, which Alice does not get, and selects bravo's item as a node; Alice Tabs bravo, whose redraw on his page throws: the Tab stands on every page, KEPT reads nowhere, and his page warns one line", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "bravo");
      typesAs(bob.view, unitId, 5, "KEPT", "human:bob");
      selectItemOf(bob.view, unitId);
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      expect(() => room.send(alice)).toThrow();
      await endOfTask();
      await room.settle();
      read.push(...outlines(room));
    })
  );
  const tabbed = ["  alpha", "    bravo"];
  expect([...read, warnings]).toEqual([tabbed, tabbed, tabbed, [MISSED_REDRAW]]);
});

test("writes nothing while its view misses the redraw of a later remote change of the same task, which a write into another block would undo: in alpha, bravo, charlie and delta, Bob types KEPT at the end of bravo, which Alice does not get, and selects delta's item as a node; Alice Tabs bravo, then delta, which reach him as two frames in one task: the first plans the carry of KEPT, and the second's redraw on his page throws; both Tabs stand on every page, KEPT reads nowhere, and his page warns one line", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("- alpha\n- bravo\n- charlie\n- delta\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const [bravo, delta] = ["bravo", "delta"].map((text) =>
        textblockId(bob.view.state.doc, text)
      );
      typesAs(bob.view, bravo, 5, "KEPT", "human:bob");
      selectItemOf(bob.view, delta);
      for (const unitId of [bravo, delta]) {
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      }
      expect(() => room.send(alice)).toThrow();
      await endOfTask();
      await room.settle();
      read.push(...outlines(room));
    })
  );
  const tabbed = ["  alpha", "    bravo", "  charlie", "    delta"];
  expect([...read, warnings]).toEqual([tabbed, tabbed, tabbed, [MISSED_REDRAW]]);
});

test("writes its carry where a remote change whose redraw threw is followed in the same task by one whose redraw lands, which draws every block again from the binding: in alpha, bravo, charlie and delta, Bob types KEPT at the end of bravo, which Alice does not get, and selects delta's item as a node; Alice Tabs delta, then bravo, which reach him as two frames in one task: the first's redraw on his page throws, and the second plans the carry of KEPT and its redraw lands; both Tabs stand on every page, KEPT reads in the tabbed bravo, and his page warns nothing", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("- alpha\n- bravo\n- charlie\n- delta\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const [bravo, delta] = ["bravo", "delta"].map((text) =>
        textblockId(bob.view.state.doc, text)
      );
      typesAs(bob.view, bravo, 5, "KEPT", "human:bob");
      selectItemOf(bob.view, delta);
      const frames: Uint8Array[] = [];
      const keep = (update: Uint8Array) => frames.push(update);
      alice.doc.on("update", keep);
      for (const unitId of [delta, bravo]) {
        caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
        expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      }
      alice.doc.off("update", keep);
      expect(frames).toHaveLength(2);
      expect(() => room.receive(bob, frames[0])).toThrow();
      room.receive(bob, frames[1]);
      await endOfTask();
      await room.settle();
      read.push(...outlines(room));
    })
  );
  const carried = ["  alpha", "    bravoKEPT", "  charlie", "    delta"];
  expect([...read, warnings]).toEqual([carried, carried, carried, []]);
});

/** A filter that refuses the next `count` redraws y-prosemirror makes of a remote change. */
function refusesRedraws(count: number): Plugin {
  let left = count;
  return new Plugin({
    filterTransaction: (tr) => {
      if (left === 0 || tr.getMeta(ySyncPluginKey)?.isChangeOrigin !== true) return true;
      left -= 1;
      return false;
    },
  });
}

test("writes nothing while its view still misses a redraw, though a flush has dropped what came before: in alpha and bravo, Alice adds charlie, which every page gets; Bob, offline, types KEPT at the end of charlie, and a filter on his page refuses one redraw; Alice Tabs charlie, which deletes only her own items; Bob reconnects, and the state answer comes as one message, whose redraw the filter refuses, then a SyncStep2 that changes nothing: the flush between the two drops what the first plans, and the flush after the SyncStep2 drops what the whole answer plans; the Tab stands on every page, KEPT reads nowhere, and his page warns once for each flush", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      writeAsBinding(alice.doc, alice.view.state.schema, (state) => {
        const { list_item, paragraph } = state.schema.nodes;
        const charlie = list_item.create(
          null,
          paragraph.create(null, state.schema.text("charlie"))
        );
        const bravo = itemOf(state.doc, textblockId(state.doc, "bravo"));
        return state.tr.insert(bravo.pos + bravo.node.nodeSize, charlie).doc;
      });
      room.sync();
      const unitId = textblockId(bob.view.state.doc, "charlie");
      room.disconnect(bob);
      typesAs(bob.view, unitId, 7, "KEPT", "human:bob");
      bob.view.updateState(
        bob.view.state.reconfigure({ plugins: [...bob.view.state.plugins, refusesRedraws(1)] })
      );
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      room.sync();
      // Whether each transaction the answer applies on his page changes his document.
      const applied: boolean[] = [];
      const note = (transaction: Y.Transaction) => {
        if (!transaction.local) applied.push(transaction.changed.size > 0);
      };
      bob.doc.on("afterTransaction", note);
      room.reconnect(bob);
      bob.doc.off("afterTransaction", note);
      read.push(applied);
      await endOfTask();
      await room.settle();
      read.push(...outlines(room));
    })
  );
  const tabbed = ["  alpha", "  bravo", "    charlie"];
  expect([...read, warnings]).toEqual([
    [true, false],
    tabbed,
    tabbed,
    tabbed,
    [MISSED_REDRAW, MISSED_REDRAW],
  ]);
});

test("writes its carry where the compensating delete of the same flush redraws the view that missed a remote change: in alpha and bravo, Bob deletes the b of bravo and types KEPT at its end, which Alice does not get, and a filter on his page refuses one redraw; Alice, stale, Tabs bravo, whose redraw on his page the filter refuses; his flush deletes her copy of the b by its item, which y-prosemirror redraws from its binding, then writes KEPT: the Tab stands on every page, bravo reads ravoKEPT, and his page warns nothing", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
      const { alice, bob } = room;
      const unitId = textblockId(bob.view.state.doc, "bravo");
      const at = positionIn(bob.view.state.doc, unitId, 0);
      bob.view.dispatch(bob.view.state.tr.delete(at, at + 1));
      typesAs(bob.view, unitId, 4, "KEPT", "human:bob");
      bob.view.updateState(
        bob.view.state.reconfigure({ plugins: [...bob.view.state.plugins, refusesRedraws(1)] })
      );
      caretAt(alice.view, positionIn(alice.view.state.doc, unitId));
      expect(pressKey(alice.view, "Tab").defaultPrevented).toBe(true);
      room.send(alice);
      await endOfTask();
      await room.settle();
      read.push(...outlines(room));
    })
  );
  const carried = ["  alpha", "    ravoKEPT"];
  expect([...read, warnings]).toEqual([carried, carried, carried, []]);
});

test("writes its carry while a heading's derived id waits in its view: under a heading Plan, in alpha and bravo, Bob types KEPT at the end of bravo, which Alice does not get; Alice Tabs bravo, and a writer that derives no heading id, as the server, renames Plan to Plans in the same frame, so the redraw on his page gives the heading its new id where y-prosemirror does not write it: KEPT reads in the tabbed bravo on every page, and his page warns nothing", async () => {
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom("# Plan\n\n- alpha\n- bravo\n", { relay: "sender" }, async (room) => {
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
      read.push(...outlines(room));
    })
  );
  const carried = ["  alpha", "    bravoKEPT"];
  expect([...read, warnings]).toEqual([
    { shown: "plans", written: "plan" },
    carried,
    carried,
    carried,
    [],
  ]);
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
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom(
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
    )
  );
  expect([...read, warnings]).toEqual([
    { shown: 2, written: 1 },
    ["bravoKEPT", "bravoKEPT", "bravoKEPT"],
    [],
  ]);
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
  const read: unknown[] = [];
  const warnings = await carryWarnings(() =>
    withRoom(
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
    )
  );
  expect([...read, warnings]).toEqual([
    ["oneX", "two", "threeZ"],
    ["one", "two", "three"],
    ["structural carry: dropped carried content the editor refused: a filter refused it"],
  ]);
});
