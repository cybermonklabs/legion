import { expect, test } from "bun:test";
import * as Y from "yjs";

import { typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { type Room, withTwoEditors } from "./two-editors";

const lineOf = (doc: Y.Doc, index: number) =>
  doc.getXmlFragment("prosemirror").get(index) as Y.XmlElement;

const textOf = (doc: Y.Doc) => {
  const parts = lineOf(doc, 0).toArray();
  expect(parts, "the parts of the first line").toHaveLength(1);
  const [text] = parts;
  if (!(text instanceof Y.XmlText)) throw new Error("the first line holds no text");
  return text;
};

const EMPTIED = {
  store: (server: Y.Doc) => {
    const text = textOf(server);
    text.delete(0, text.length);
  },
};

test("what two people type at once into an emptied line goes into the one text that it holds", async () => {
  await withTwoEditors(
    "Gone\n\nStays\n",
    ({ alice, aliceDoc, bob, server, sync }: Room) => {
      const stored = textOf(server)._item?.id;
      placeCaret(alice, 1);
      placeCaret(bob, 1);
      for (const letter of "Ann") typeText(alice, letter);
      for (const letter of "Bob") typeText(bob, letter);
      sync();
      for (const doc of [server, aliceDoc]) {
        expect(textOf(doc)._item?.id).toEqual(stored);
        expect(textOf(doc)).toHaveLength("AnnBob".length);
      }
      for (const { state } of [alice, bob]) {
        expect(state.doc.child(0).textContent).toMatch(/^(AnnBob|BobAnn)$/);
      }
    },
    EMPTIED
  );
});

test("a page that opens a document and writes in it leaves the empty text of another line alone", async () => {
  await withTwoEditors(
    "Gone\n\nStays\n",
    ({ alice, aliceDoc, bob, server, sync }: Room) => {
      const stored = textOf(server)._item?.id;
      placeCaret(alice, alice.state.doc.content.size - 1);
      typeText(alice, "!");
      sync();
      expect(bob.state.doc.child(1).textContent).toBe("Stays!");
      for (const doc of [server, aliceDoc]) {
        expect(textOf(doc)._item?.id).toEqual(stored);
        expect(textOf(doc)).toHaveLength(0);
      }
    },
    EMPTIED
  );
});
