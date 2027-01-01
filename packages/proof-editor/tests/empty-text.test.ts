import { expect, test } from "bun:test";
import { Fragment, Node } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import { pressKey, typeText } from "./marks-editor";
import { placeCaret } from "./paste";
import { endOfParagraph, RELAY, type Room, withTwoEditors } from "./two-editors";

const lineOf = (doc: Y.Doc, index: number) =>
  doc.getXmlFragment("prosemirror").get(index) as Y.XmlElement;

const textOf = (doc: Y.Doc, index = 0) => {
  const parts = lineOf(doc, index).toArray();
  expect(parts, `the parts of line ${index}`).toHaveLength(1);
  const [text] = parts;
  if (!(text instanceof Y.XmlText)) throw new Error(`line ${index} holds no text`);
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

test("what two people type at once into a line that Enter has just made stands there once", async () => {
  await withTwoEditors("Stays\n", ({ alice, aliceDoc, bob, bobDoc, server, sync }: Room) => {
    placeCaret(alice, endOfParagraph(alice.state.doc, 0));
    pressKey(alice, "Enter");
    sync();
    for (const view of [alice, bob]) placeCaret(view, endOfParagraph(view.state.doc, 1));
    typeText(alice, "A");
    typeText(bob, "B");
    const [hers, his] = [aliceDoc, bobDoc].map((doc) => Y.encodeStateAsUpdate(doc));
    Y.applyUpdate(aliceDoc, his, RELAY);
    Y.applyUpdate(bobDoc, hers, RELAY);
    typeText(alice, "nn");
    typeText(bob, "ob");
    sync();
    for (const doc of [server, aliceDoc]) expect(textOf(doc, 1)).toHaveLength("AnnBob".length);
    for (const { state } of [alice, bob]) {
      expect(state.doc.child(1).textContent).toMatch(/^(AnnBob|BobAnn)$/);
    }
  });
});

function putPicture({ dispatch, state }: EditorView): void {
  const picture = state.schema.nodes.image?.create({ src: "https://example.com/chart.png" });
  if (picture === undefined) throw new Error("the schema has no picture");
  dispatch(state.tr.replaceSelectionWith(picture));
}

for (const { what, holds, act } of [
  {
    what: "a line break",
    holds: ["hardbreak"],
    act: (view: EditorView) => void pressKey(view, "Shift-Enter"),
  },
  { what: "a picture", holds: ["image"], act: putPicture },
  {
    what: "a picture that goes again",
    holds: [],
    act: (view: EditorView) => {
      putPicture(view);
      const { to } = view.state.selection;
      view.dispatch(view.state.tr.delete(to - 1, to));
    },
  },
]) {
  test(`what somebody types into a new line stays where another puts ${what} there before it arrives`, async () => {
    await withTwoEditors("Stays\n", ({ alice, bob, server, sync }: Room) => {
      placeCaret(alice, endOfParagraph(alice.state.doc, 0));
      pressKey(alice, "Enter");
      sync();
      for (const view of [alice, bob]) placeCaret(view, endOfParagraph(view.state.doc, 1));
      typeText(bob, "Bob");
      act(alice);
      sync();
      for (const { state } of [alice, bob]) {
        const parts = state.doc.child(1).children.map(({ text, type }) => text ?? type.name);
        expect(parts).toEqual(["Bob", ...holds]);
      }
      expect(lineOf(server, 1).toString()).toContain("Bob");
    });
  });
}

test("a page that writes the whole document anew leaves what is typed in its empty line there", async () => {
  await withTwoEditors("Alpha\n\nOmega\n", ({ alice, bob, sync }: Room) => {
    placeCaret(bob, endOfParagraph(bob.state.doc, 0));
    pressKey(bob, "Enter");
    sync();
    typeText(bob, "Bob");
    const { doc, schema, tr } = alice.state;
    const anew = Node.fromJSON(schema, doc.toJSON()).content;
    const first = schema.nodes.paragraph?.create(null, schema.text("First")) ?? null;
    alice.dispatch(tr.replaceWith(0, doc.content.size, Fragment.from(first).append(anew)));
    sync();
    for (const { state } of [alice, bob]) {
      expect(state.doc.children.map(({ textContent }) => textContent)).toEqual([
        "First",
        "Alpha",
        "Bob",
        "Omega",
      ]);
    }
  });
});
