/**
 * The structural carry's write on the page (src/structural-carry-plugin.ts), on real editors in
 * the room of tests/carry-test-room.ts: what it leaves unwritten where the editor's view is stale,
 * and where the editor refuses one plan of those a microtask writes together.
 */

import { expect, spyOn, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin } from "@milkdown/kit/prose/state";
import * as Y from "yjs";
import { endOfTask } from "../src/progressive-build";
import { STRUCTURAL_CARRY_TR_META } from "../src/structural-carry-plugin";
import { nodeById, positionIn, textblockId, textOf } from "./carry-documents";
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

test("writes nothing into a block its view shows stale, as y-prosemirror leaves the view where restoring the page's node selection throws: in alpha and bravo, Bob types KEPT at the end of bravo, which Alice does not get, and selects bravo's item as a node; Alice Tabs bravo, whose redraw on his page throws: the Tab stands on every page, KEPT reads nowhere, and his page warns one line", async () => {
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
  expect(read).toEqual([
    tabbed,
    tabbed,
    tabbed,
    [
      "structural carry: dropped what it carries into 1 block that the editor's view shows otherwise than its binding holds, as a redraw of a remote change that threw leaves it",
    ],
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
    [
      "structural carry: dropped the carried content of one transaction, which the editor refused: a filter refused it",
    ],
  ]);
});
