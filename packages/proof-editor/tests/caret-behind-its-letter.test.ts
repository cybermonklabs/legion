import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";

import { type CursorPlace, cursorPlace, returnCursor } from "../src/cursor-place";
import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import { inputOf, placeCaret } from "./paste";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

const PICTURE = "/api/v1/artifacts/1/image.png";

const lineOf = (doc: Y.Doc, index = 0) =>
  doc.getXmlFragment("prosemirror").get(index) as Y.XmlElement;

const lettersOf = (text: Y.XmlText) =>
  (text.toDelta() as { insert: string }[]).map(({ insert }) => insert).join("");

const shown = (doc: Y.Doc, index = 0) =>
  lineOf(doc, index)
    .toArray()
    .map((child) => (child instanceof Y.XmlText ? lettersOf(child) : "*"))
    .join("");

function atCaret(view: EditorView, words: string): void {
  const { $head, empty } = view.state.selection;
  expect(empty, "a caret").toBe(true);
  expect($head.parent.textBetween(0, $head.parentOffset, "", "*"), "before the caret").toBe(words);
}

interface Place {
  readonly after: string;
  readonly before: string;
  readonly markdown: string;
  readonly name: string;
  readonly oneText: boolean;
  readonly store?: (server: Y.Doc) => void;
}

const PLACES: readonly Place[] = [
  { after: "", before: "Alpha", markdown: "Alpha\n", name: "at the end of a text", oneText: true },
  {
    after: "pha",
    before: "Al",
    markdown: "Alpha\n",
    name: "in the middle of a word",
    oneText: true,
  },
  { after: "", before: "Hi @bob", markdown: "Hi @bob\n", name: "behind a mention", oneText: true },
  {
    after: " end",
    before: "Hi*",
    markdown: `Hi![a picture](${PICTURE}) end\n`,
    name: "behind a picture with words after it",
    oneText: true,
  },
  {
    after: "",
    before: "Hi*",
    markdown: `Hi![a picture](${PICTURE})\n`,
    name: "behind a picture at the end of a line",
    oneText: false,
  },
  {
    after: "Alpha",
    before: "",
    markdown: "Alpha\n",
    name: "at the start of a line that holds words",
    oneText: true,
  },
  {
    after: "* end",
    before: "",
    markdown: `![a picture](${PICTURE}) end\n`,
    name: "in front of a picture that a line starts with",
    oneText: false,
  },
  {
    after: "end",
    before: "Alpha*",
    markdown: "Alpha\\\nend\n",
    name: "right behind a line break",
    oneText: true,
  },
  { after: "", before: "", markdown: "", name: "in an empty line", oneText: false },
  {
    after: "",
    before: "",
    markdown: "Gone\n",
    name: "in a line whose words were all deleted",
    oneText: true,
    store: (server) => {
      const words = lineOf(server).get(0) as Y.XmlText;
      words.delete(0, words.length);
    },
  },
];

function selectText(view: EditorView, from: number, to: number): void {
  const { doc, tr } = view.state;
  view.dispatch(tr.setSelection(TextSelection.create(doc, from, to)));
}

const orders = [
  { alices: 1, bobs: 2, name: "mine first" },
  { alices: 2, bobs: 1, name: "theirs first" },
] as const;

function inOrder({ aliceDoc, bobDoc }: Room, { alices, bobs }: (typeof orders)[number]): void {
  aliceDoc.clientID = alices;
  bobDoc.clientID = bobs;
}

for (const place of PLACES.filter(({ oneText }) => oneText)) {
  for (const order of orders) {
    test(`two who type at once ${place.name} write whole words, ${order.name}`, async () => {
      const typing = (room: Room) => {
        const { alice, bob, server, sync } = room;
        inOrder(room, order);
        placeCaret(alice, 1 + place.before.length);
        placeCaret(bob, 1 + place.before.length);
        for (const [mine, theirs] of ["aB", "lo", "ib", "cs"].map((pair) => [...pair])) {
          typeText(alice, mine ?? "");
          typeText(bob, theirs ?? "");
          sync();
        }
        const words = order.alices === 1 ? "alicBobs" : "Bobsalic";
        expect(shown(server)).toBe(`${place.before}${words}${place.after}`);
      };
      await withTwoEditors(place.markdown, typing, { store: place.store });
    });
  }
}

for (const place of PLACES) {
  test(`a caret ${place.name} stays there when somebody else writes at it, and I type on`, async () => {
    const typing = ({ alice, bob, server, sync }: Room) => {
      placeCaret(alice, 1 + place.before.length);
      placeCaret(bob, 1 + place.before.length);
      for (const letter of "Bob") {
        typeText(bob, letter);
        sync();
      }
      atCaret(alice, place.before);
      typeText(alice, "a");
      sync();
      typeText(alice, "l");
      sync();
      expect(shown(server)).toBe(`${place.before}alBob${place.after}`);
      atCaret(alice, `${place.before}al`);
    };
    await withTwoEditors(place.markdown, typing, { store: place.store });
  });
}

for (const forward of [true, false]) {
  const made = forward ? "forward" : "backward";
  for (const { at, ends, name, typed } of [
    { at: [2], ends: "ABoblpha", name: "where it starts", typed: "ABobxha" },
    { at: [4], ends: "AlpBobha", name: "where it ends", typed: "AxBobha" },
    { at: [4, 2], ends: "ABoblpBobha", name: "at both of its ends", typed: "ABobxBobha" },
  ]) {
    test(`a selection made ${made} keeps its words when somebody else writes ${name}, and the next key takes those alone`, async () => {
      await withTwoEditors("Alpha\n", ({ alice, bob, server, sync }) => {
        const [from, to] = [2, 4];
        alice.dispatch(
          alice.state.tr.setSelection(
            TextSelection.create(alice.state.doc, forward ? from : to, forward ? to : from)
          )
        );
        for (const place of at) {
          placeCaret(bob, place);
          for (const letter of "Bob") {
            typeText(bob, letter);
            sync();
          }
        }
        const { anchor, head, from: start, to: end } = alice.state.selection;
        expect(alice.state.doc.textContent).toBe(ends);
        expect(alice.state.doc.textBetween(start, end)).toBe("lp");
        expect(anchor < head).toBe(forward);

        typeText(alice, "x");
        sync();
        expect(shown(server)).toBe(typed);
      });
    });
  }
}

for (const order of orders) {
  test(`a caret behind what an input method composes in a word stays behind it when somebody else writes there, ${order.name}`, async () => {
    await withTwoEditors("Alpha\n", (room) => {
      const { alice, bob, server, sync } = room;
      inOrder(room, order);
      placeCaret(alice, 3);
      placeCaret(bob, 3);
      alice.dom.focus();
      inputOf(alice).composing = true;
      typeText(alice, "に");
      typeText(bob, "B");
      sync();
      const mineFirst = order.alices === 1;
      atCaret(alice, mineFirst ? "Alに" : "AlBに");
      typeText(alice, "ほ");
      typeText(bob, "o");
      sync();
      inputOf(alice).composing = false;
      expect(shown(server)).toBe(mineFirst ? "AlにほBopha" : "AlBoにほpha");
    });
  });
}

test("a caret behind my words stays there when somebody else writes behind them, and one Undo takes back mine alone", async () => {
  await withTwoEditors(
    "Alpha\n",
    (room) => {
      const { alice, bob, server, sync } = room;
      placeCaret(alice, 6);
      typeText(alice, "mine");
      sync();
      placeCaret(bob, 10);
      for (const letter of "Bob") {
        typeText(bob, letter);
        sync();
      }
      atCaret(alice, "Alphamine");
      pressKey(alice, "Mod-z");
      sync();
      expect(shown(server)).toBe("AlphaBob");
      expect(alice.state.doc.textContent).toBe("AlphaBob");
    },
    SHARED_UNDO
  );
});

async function afterABreak(
  markdown: string,
  put: (view: EditorView) => void,
  theyWrite: (text: Y.XmlText) => void,
  look: (view: EditorView) => void
): Promise<void> {
  const copy = new Y.Doc();
  let place: CursorPlace | undefined;
  await withMarksEditor(markdown, ({ view, ydoc }) => {
    put(view);
    place = JSON.parse(JSON.stringify(cursorPlace(view)));
    Y.applyUpdate(copy, Y.encodeStateAsUpdate(ydoc));
  });
  theyWrite(lineOf(copy).get(0) as Y.XmlText);
  await withMarksEditor(copy, ({ view }) => {
    if (place === undefined) throw new Error("the editor gave no place");
    expect(returnCursor(view, place, { reveal: false })).toBe("back");
    look(view);
  });
}

for (const [name, before] of [
  ["at the end of a line", "Alpha"],
  ["in a word", "Al"],
  ["at the start of a line", ""],
] as const) {
  test(`a caret ${name} comes back after a break to where it stood when somebody else wrote there`, () =>
    afterABreak(
      "Alpha\n",
      (view) => placeCaret(view, 1 + before.length),
      (text) => text.insert(before.length, "Bob"),
      (view) => atCaret(view, before)
    ));
}

for (const forward of [true, false]) {
  for (const [name, at] of [
    ["right in front of them", 1],
    ["right behind them", 3],
  ] as const) {
    test(`a selection made ${forward ? "forward" : "backward"} comes back after a break with its words alone when somebody else wrote ${name}`, () =>
      afterABreak(
        "Alpha\n",
        (view) => {
          const [from, to] = forward ? [2, 4] : [4, 2];
          const { doc, tr } = view.state;
          view.dispatch(tr.setSelection(TextSelection.create(doc, from, to)));
        },
        (text) => text.insert(at, "Bob"),
        ({ state: { doc, selection } }) => {
          expect(doc.textBetween(selection.from, selection.to)).toBe("lp");
          expect(selection.anchor < selection.head).toBe(forward);
        }
      ));
  }
}

test("after an Undo of a deletion of a word and its space my next key leaves what somebody else typed there", async () => {
  await withTwoEditors(
    "Hello big world\n",
    ({ alice, bob, server, sync }) => {
      selectText(alice, 6, 10);
      pressKey(alice, "Backspace");
      sync();
      placeCaret(bob, 6);
      typeText(bob, "xy");
      sync();
      pressKey(alice, "Mod-z");
      sync();
      expect(shown(server)).toBe("Hello bigxy world");
      typeText(alice, "Q");
      sync();
      expect(shown(server)).toBe("HelloQxy world");
    },
    SHARED_UNDO
  );
});

test("after an Undo and a Redo of typing over a word my next key leaves what somebody else types right behind it", async () => {
  await withTwoEditors(
    "abcdefgh\n",
    ({ alice, bob, server, sync }) => {
      selectText(alice, 4, 6);
      typeText(alice, "XY");
      sync();
      pressKey(alice, "Mod-z");
      pressKey(alice, "Mod-y");
      sync();
      placeCaret(bob, 6);
      typeText(bob, "1");
      sync();
      expect(shown(server)).toBe("abcXY1fgh");
      typeText(alice, "Q");
      sync();
      expect(shown(server)).toBe("abcQ1fgh");
    },
    SHARED_UNDO
  );
});

test("what I type over a selected word arrives after two others emptied the list above it at once", async () => {
  await withTwoEditors(
    "- one\n- two\n\nHello big world\n",
    ({ alice, aliceDoc, bob, server, sync }) => {
      const word = alice.state.doc.content.size - 10;
      selectText(alice, word, word + 3);
      const before = Y.encodeStateAsUpdate(aliceDoc);
      for (const item of [0, 1]) {
        const other = new Y.Doc();
        Y.applyUpdate(other, before);
        const known = Y.encodeStateVector(other);
        lineOf(other).delete(item, 1);
        Y.applyUpdate(aliceDoc, Y.encodeStateAsUpdate(other, known), "another reader");
      }
      typeText(alice, "Q");
      sync();
      expect(shown(server)).toBe("Hello Q world");
      expect(bob.state.doc.textContent).toBe("Hello Q world");
    },
    SHARED_UNDO
  );
});
