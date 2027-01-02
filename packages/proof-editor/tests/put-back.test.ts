import { expect, spyOn, test } from "bun:test";
import type * as Y from "yjs";

import { blockIdOf } from "../src/lib-headless.js";
import { pressKey } from "./marks-editor";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

const DOCUMENT = "Alpha\n\nBravo\n\nCharlie";

const NOWHERE = "0:0";

const named = (server: Y.Doc) => {
  for (const [index, block] of server.getXmlFragment("prosemirror").toArray().entries()) {
    (block as Y.XmlElement).setAttribute("blockId", "abcd".charAt(index));
  }
};

const textOf = ({ alice }: Room) => alice.state.doc.content.content.map((node) => node.textContent);

for (const { place, shown, where } of [
  {
    place: { after: "a", before: "c", own: "b" },
    shown: ["Alpha", "Bravo", "typed", "Charlie"],
    where: "after its own paragraph, which still stands",
  },
  {
    place: { after: "a", before: "c", own: "gone" },
    shown: ["Alpha", "typed", "Bravo", "Charlie"],
    where: "after the paragraph that stood above it",
  },
  {
    place: { after: "gone", before: "a", own: "gone" },
    shown: ["typed", "Alpha", "Bravo", "Charlie"],
    where: "in front of the paragraph that stood below it",
  },
  {
    place: {},
    shown: ["Alpha", "Bravo", "Charlie", "typed"],
    where: "at the end of a document that holds none of its neighbours",
  },
]) {
  test(`removed words go back ${where}, and one Undo takes them out again`, async () => {
    await withTwoEditors(
      DOCUMENT,
      (room) => {
        const putBack = room.aliceHandle.putBackWords({ block: NOWHERE, place, text: "typed" });
        room.sync();
        expect(textOf(room)).toEqual(shown);
        expect(textOf({ ...room, alice: room.bob })).toEqual(shown);
        expect(putBack).toEqual([
          blockIdOf(room.alice.state.doc.child(shown.indexOf("typed"))) ?? "no block",
        ]);

        pressKey(room.alice, "Mod-z");
        expect(textOf(room)).toEqual(["Alpha", "Bravo", "Charlie"]);
      },
      { ...SHARED_UNDO, store: named }
    );
  });
}

test("each line goes back as a paragraph of its own, and Undo leaves what was typed just before", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      room.alice.dispatch(room.alice.state.tr.insertText("!", 1 + "Alpha".length));
      room.aliceHandle.putBackWords({ block: NOWHERE, place: { after: "a" }, text: "one\ntwo" });
      expect(textOf(room)).toEqual(["Alpha!", "one", "two", "Bravo", "Charlie"]);
      pressKey(room.alice, "Mod-z");
      expect(textOf(room)).toEqual(["Alpha!", "Bravo", "Charlie"]);
    },
    { ...SHARED_UNDO, store: named }
  );
});

test("a page that cannot change its document puts nothing back, and says so", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      room.aliceHandle.setAccess("read");
      expect(
        room.aliceHandle.putBackWords({ block: NOWHERE, place: {}, text: "typed" })
      ).toBeUndefined();
      expect(textOf(room)).toEqual(["Alpha", "Bravo", "Charlie"]);
    },
    { ...SHARED_UNDO, store: named }
  );
});

for (const order of [
  [0, 1],
  [1, 0],
] as const) {
  test(`words of two paragraphs that are gone go back between the blocks that stand, the ${order[0] === 0 ? "first" : "second"} piece first`, async () => {
    await withTwoEditors(
      "Alpha\n\nBravo\n\nCharlie\n\nDelta",
      (room) => {
        const fragment = room.aliceDoc.getXmlFragment("prosemirror");
        const pieces = ["one", "two"].map((text, index) => {
          const item = (fragment.get(index + 1) as Y.XmlElement)._item as Y.Item;
          return { block: `${item.id.client}:${item.id.clock}`, place: { own: "gone" }, text };
        });
        room.server.getXmlFragment("prosemirror").delete(1, 2);
        room.sync();
        expect(textOf(room)).toEqual(["Alpha", "Delta"]);

        const [first, second] = order.map((index) => pieces[index] as (typeof pieces)[number]);
        const blocks = room.aliceHandle.putBackWords(first as (typeof pieces)[number]) ?? [];
        const place = {
          own: "gone",
          ...(order[0] === 0 ? { behind: blocks } : { ahead: blocks }),
        };
        room.aliceHandle.putBackWords({ ...(second as (typeof pieces)[number]), place });
        room.sync();

        expect(textOf(room)).toEqual(["Alpha", "one", "two", "Delta"]);
        expect(textOf({ ...room, alice: room.bob })).toEqual(["Alpha", "one", "two", "Delta"]);
      },
      { ...SHARED_UNDO, store: named }
    );
  });
}

for (const [side, texts] of [
  ["behind", ["one", "two"]],
  ["ahead", ["two", "one"]],
] as const) {
  test(`two pieces of a block that still stands keep their order where "${texts[0]}" goes back first`, async () => {
    await withTwoEditors(
      DOCUMENT,
      (room) => {
        const piece = { block: NOWHERE, place: { own: "b" } };
        const blocks = room.aliceHandle.putBackWords({ ...piece, text: texts[0] }) ?? [];
        const place = {
          own: "b",
          ...(side === "behind" ? { behind: blocks } : { ahead: blocks }),
        };
        room.aliceHandle.putBackWords({ ...piece, place, text: texts[1] });

        expect(textOf(room)).toEqual(["Alpha", "Bravo", "one", "two", "Charlie"]);
      },
      { ...SHARED_UNDO, store: named }
    );
  });
}

test("the caret stands behind the words that went back, and the page shows them", async () => {
  await withTwoEditors(
    DOCUMENT,
    (room) => {
      const shown: (string | null)[] = [];
      const scrolls = spyOn(
        room.alice.dom.ownerDocument.defaultView?.Element.prototype as Element,
        "scrollIntoView"
      ).mockImplementation(function (this: Element) {
        shown.push(this.textContent);
      });
      room.bob.focus();
      try {
        room.aliceHandle.putBackWords({
          block: NOWHERE,
          place: { after: "a" },
          text: "one\ntwo",
        });
      } finally {
        scrolls.mockRestore();
      }
      const { $from, empty } = room.alice.state.selection;

      expect({ at: $from.parentOffset, empty, line: $from.parent.textContent }).toEqual({
        at: 3,
        empty: true,
        line: "two",
      });
      expect(room.alice.hasFocus()).toBe(true);
      expect(shown.at(-1)).toBe("two");
    },
    { ...SHARED_UNDO, store: named }
  );
});
