import { expect, test } from "bun:test";
import type * as Y from "yjs";

import { blockIdOf } from "../src/lib-headless.js";
import { pressKey } from "./marks-editor";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

const DOCUMENT = "Alpha\n\nBravo\n\nCharlie";

const named = (server: Y.Doc) => {
  for (const [index, name] of ["a", "b", "c"].entries()) {
    (server.getXmlFragment("prosemirror").get(index) as Y.XmlElement).setAttribute("blockId", name);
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
        const putBack = room.aliceHandle.putBackWords({ place, text: "typed" });
        room.sync();
        expect(textOf(room)).toEqual(shown);
        expect(textOf({ ...room, alice: room.bob })).toEqual(shown);
        expect(blockIdOf(room.alice.state.doc.child(shown.indexOf("typed")))).toBe(
          putBack?.block ?? "no block"
        );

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
      room.aliceHandle.putBackWords({ place: { after: "a" }, text: "one\ntwo" });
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
      expect(room.aliceHandle.putBackWords({ place: {}, text: "typed" })).toBeUndefined();
      expect(textOf(room)).toEqual(["Alpha", "Bravo", "Charlie"]);
    },
    { ...SHARED_UNDO, store: named }
  );
});
