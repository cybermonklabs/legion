import { expect, test } from "bun:test";
import { Fragment, Slice } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { updateYFragment } from "y-prosemirror";
import * as Y from "yjs";

import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import { inputOf, pasteEvent, placeCaret } from "./paste";
import { buildInBatches, paragraphs } from "./progressive-build-fixture";
import { seeded } from "./seeded";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

interface Letter {
  readonly id: string;
  readonly letter: string;
}

function textIn(fragment: Y.XmlFragment): Y.XmlText {
  const line = fragment.get(0);
  const text = line instanceof Y.XmlElement ? line.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) throw new Error("the first line holds no text");
  return text;
}

function lettersOf(fragment: Y.XmlFragment): Letter[] {
  const letters: Letter[] = [];
  for (let item = textIn(fragment)._start; item !== null; item = item.right) {
    if (item.deleted || !(item.content instanceof Y.ContentString)) continue;
    for (const [at, letter] of [...item.content.str].entries()) {
      letters.push({ id: `${item.id.client}:${item.id.clock + at}`, letter });
    }
  }
  return letters;
}

function marking(letters: readonly Letter[], known: readonly Letter[], [open, close]: string) {
  const ids = new Set(known.map(({ id }) => id));
  return letters
    .map(({ id, letter }) => (ids.has(id) ? letter : `${open}${letter}${close}`))
    .join("")
    .replaceAll(`${close}${open}`, "");
}

function written(fragment: Y.XmlFragment, act: () => void): { now: string; was: string } {
  const before = lettersOf(fragment);
  act();
  const after = lettersOf(fragment);
  return { now: marking(after, before, "[]"), was: marking(before, after, "{}") };
}

const caretAt = (view: EditorView, index: number) => placeCaret(view, 1 + index);

function select(view: EditorView, from: number, to: number): void {
  const { doc, tr } = view.state;
  view.dispatch(tr.setSelection(TextSelection.create(doc, 1 + from, 1 + to)));
}

function deleteTheLetterBefore(view: EditorView): void {
  const { from } = view.state.selection;
  view.dispatch(view.state.tr.delete(from - 1, from));
}

interface Act {
  readonly act: (view: EditorView) => void;
  readonly before?: (view: EditorView) => void;
  readonly line: string;
  readonly name: string;
  readonly now: string;
  readonly undo?: "local" | "shared";
  readonly was: string;
}

const AT_THE_CARET: readonly Act[] = [
  {
    act: (view) => typeText(view, " "),
    before: (view) => caretAt(view, 5),
    line: "Hello world",
    name: "a space in front of a space",
    now: "Hello[ ] world",
    was: "Hello world",
  },
  {
    act: (view) => typeText(view, "A"),
    before: (view) => caretAt(view, 0),
    line: "Alpha",
    name: "a line's first letter once more in front of it",
    now: "[A]Alpha",
    was: "Alpha",
  },
  {
    act: deleteTheLetterBefore,
    before: (view) => caretAt(view, 2),
    line: "book",
    name: "Backspace behind the first of two equal letters",
    now: "bok",
    was: "b{o}ok",
  },
  {
    act: deleteTheLetterBefore,
    before: (view) => caretAt(view, 3),
    line: "book",
    name: "Backspace behind the second of two equal letters",
    now: "bok",
    was: "bo{o}k",
  },
  {
    act: (view) => view.dispatch(view.state.tr.deleteSelection()),
    before: (view) => select(view, 1, 3),
    line: "banana",
    name: "a selection that is deleted in front of its equal",
    now: "bana",
    was: "b{an}ana",
  },
  {
    act: (view) => pasteEvent(view, { text: "wool" }),
    before: (view) => caretAt(view, 6),
    line: "Hello world",
    name: "a paste that begins like the word behind it",
    now: "Hello [wool]world",
    was: "Hello world",
  },
  {
    act: (view) => pasteEvent(view, { text: "old hell" }),
    before: (view) => caretAt(view, 4),
    line: "hello",
    name: "a paste that ends like what stands before it",
    now: "hell[old hell]o",
    was: "hello",
  },
  {
    act: (view) => typeText(view, "a"),
    before: (view) => select(view, 1, 3),
    line: "banana",
    name: "a selection that is typed over with a letter it begins with",
    now: "baana",
    was: "ba{n}ana",
  },
  {
    act: (view) => {
      view.dom.focus();
      inputOf(view).composing = true;
      typeText(view, "に");
      const { from } = view.state.selection;
      view.dispatch(view.state.tr.insertText("日", from - 1, from));
      inputOf(view).composing = false;
    },
    before: (view) => caretAt(view, 0),
    line: "日光",
    name: "an input method that turns what it wrote into the letter behind it",
    now: "[日]日光",
    was: "日光",
  },
  ...(["local", "shared"] as const).map((undo) => ({
    act: (view: EditorView) => pressKey(view, "Mod-z"),
    before: (view: EditorView) => {
      caretAt(view, 2);
      deleteTheLetterBefore(view);
    },
    line: "book",
    name: `a ${undo} Undo of a Backspace behind the first of two equal letters`,
    now: "b[o]ok",
    undo,
    was: "bok",
  })),
];

for (const { act, before, line, name, now, undo, was } of AT_THE_CARET) {
  test(`the page writes at the caret: ${name}`, async () => {
    await withMarksEditor(
      `${line}\n`,
      ({ view, ydoc }) => {
        before?.(view);
        expect(written(ydoc.getXmlFragment("prosemirror"), () => act(view))).toEqual({ now, was });
      },
      undo === undefined ? {} : { undo }
    );
  });
}

test("the page writes bold on the first of two equal letters there", async () => {
  await withMarksEditor("book\n", ({ view, ydoc }) => {
    const fragment = ydoc.getXmlFragment("prosemirror");
    const { strong } = view.state.schema.marks;
    if (strong === undefined) throw new Error("the schema holds no bold");
    select(view, 1, 2);
    const bold = strong.create();
    const addBold = () => view.dispatch(view.state.tr.addMark(2, 3, bold));
    expect(written(fragment, addBold)).toEqual({ now: "book", was: "book" });
    expect(textIn(fragment).toDelta()).toEqual([
      { insert: "b" },
      { attributes: { strong: bold.attrs }, insert: "o" },
      { insert: "ok" },
    ]);
  });
});

function runsOfTheFirstLine({ state }: EditorView): (string | undefined)[][] {
  return state.doc
    .child(0)
    .children.map(({ marks, text, type }) => [text ?? type.name, ...marks.map((m) => m.type.name)]);
}

function joinTheFirstLines(view: EditorView): void {
  view.dispatch(view.state.tr.join(view.state.doc.child(0).nodeSize));
}

for (const { act, lines, name, runs } of [
  {
    act: joinTheFirstLines,
    lines: "**Alpha** beta\n\ngamma\\\ndelta\n",
    name: "two lines that Backspace joins, the first of which begins in bold",
    runs: [["Alpha", "strong"], [" betagamma"], ["hardbreak"], ["delta"]],
  },
  {
    act: joinTheFirstLines,
    lines: "[Alpha](https://example.com/) beta\n\ngamma\\\ndelta\n",
    name: "two lines that Backspace joins, the first of which begins with a link",
    runs: [["Alpha", "link"], [" betagamma"], ["hardbreak"], ["delta"]],
  },
  {
    act: (view: EditorView) => {
      const { schema, tr } = view.state;
      const { strong } = schema.marks;
      if (strong === undefined) throw new Error("the schema holds no bold");
      const words = [schema.text("big", [strong.create()]), schema.text(" and old ")];
      view.dispatch(tr.replace(7, 7, new Slice(Fragment.from(words), 0, 0)));
    },
    lines: "Hello world\n",
    name: "a paste that begins in bold and ends plain",
    runs: [["Hello "], ["big", "strong"], [" and old world"]],
  },
]) {
  test(`a page that loads again shows each word with its own marks after ${name}`, async () => {
    const copy = new Y.Doc();
    await withMarksEditor(lines, ({ view, ydoc }) => {
      act(view);
      expect(runsOfTheFirstLine(view)).toEqual(runs);
      Y.applyUpdate(copy, Y.encodeStateAsUpdate(ydoc));
    });
    await withMarksEditor(copy, ({ view }) => expect(runsOfTheFirstLine(view)).toEqual(runs));
  });
}

test("bold over a line of many breaks reads the size of each of its parts once at most", async () => {
  await withMarksEditor("\n", ({ view }) => {
    const { schema } = view.state;
    const { hardbreak, paragraph } = schema.nodes;
    const { strong } = schema.marks;
    if (!hardbreak || !paragraph || !strong) throw new Error("the schema lacks a part of the line");
    const parts = Array.from({ length: 100 }, () => [schema.text("a"), hardbreak.create()]).flat();
    let reads = 0;
    const boldParts = parts.map((part) =>
      Object.defineProperty(part.mark([strong.create()]), "nodeSize", {
        get: () => {
          reads += 1;
          return 1;
        },
      })
    );
    const [plain, bold] = [parts, boldParts].map((line) =>
      schema.topNodeType.create(null, paragraph.create(null, line))
    );
    const ydoc = new Y.Doc();
    const fragment = ydoc.getXmlFragment("prosemirror");
    const meta = { isOMark: new Map(), mapping: new Map() };
    updateYFragment(ydoc, fragment, plain, meta);
    const caret = bold?.resolve(1 + parts.length);
    reads = 0;
    updateYFragment(ydoc, fragment, bold, meta, caret);
    expect(reads).toBeGreaterThan(0);
    expect(reads).toBeLessThanOrEqual(parts.length);
  });
});

for (const [name, caret] of [
  ["as far into another line as the words end in this one", 23],
  ["before the place in the line", 1],
  ["at the end of the line", 12],
] as const) {
  test(`what is written with the caret ${name} goes where y-prosemirror compares from the left`, async () => {
    await withMarksEditor("Hello world\n\nAnother line\n", ({ view, ydoc }) => {
      placeCaret(view, caret);
      const insert = () => view.dispatch(view.state.tr.insertText(" big", 6));
      expect(written(ydoc.getXmlFragment("prosemirror"), insert)).toEqual({
        now: "Hello [big ]world",
        was: "Hello world",
      });
    });
  });
}

test("in 500 generated acts in a text of two letters each letter that an act does not reach stays the same one", async () => {
  await withMarksEditor("abab abba aabb\n", ({ view, ydoc }) => {
    const fragment = ydoc.getXmlFragment("prosemirror");
    const next = seeded(1);
    const some = (most: number) =>
      Array.from({ length: next(most + 1) }, () => "ab".charAt(next(2))).join("");
    for (let round = 0; round < 500; round += 1) {
      const before = lettersOf(fragment);
      const from = next(before.length + 1);
      const to = Math.min(before.length, from + (next(2) === 0 ? 0 : next(4)));
      const typed = before.length - (to - from) < 4 ? "abab" : some(before.length > 24 ? 1 : 3);
      const said = `${round}: ${before.map(({ letter }) => letter).join("")}, ${from} to ${to} becomes "${typed}"`;
      select(view, from, to);
      view.dispatch(
        typed === "" ? view.state.tr.deleteSelection() : view.state.tr.insertText(typed)
      );
      const after = lettersOf(fragment);
      expect(after.slice(0, from), said).toEqual(before.slice(0, from));
      expect(after.slice(from + typed.length), said).toEqual(before.slice(to));
    }
  });
});

test("the page writes at the caret while it still draws the document", async () => {
  let space: unknown;
  await buildInBatches(
    paragraphs(160),
    {
      heldAfterTheFirstBatch: ({ fragment, view }) => {
        caretAt(view, "Paragraph".length);
        space = written(fragment, () => typeText(view, " "));
      },
    },
    () => undefined
  );
  expect(space).toEqual({
    now: "Paragraph[ ] 0 of the ledger.",
    was: "Paragraph 0 of the ledger.",
  });
});

const KEYS_BETWEEN = [1, 2, 3, 9];

function lineText(line: unknown): string {
  const delta = ((line as Y.XmlElement).get(0) as Y.XmlText).toDelta() as { insert: string }[];
  return delta.map(({ insert }) => insert).join("");
}

function lettersBy({ state }: EditorView, name: string): string[] {
  return state.doc.children.map((line) =>
    line.children
      .filter(({ marks }) =>
        marks.some(
          ({ attrs, type }) => type.name === "proofAuthored" && attrs.by === `human:${name}`
        )
      )
      .map(({ text }) => text)
      .join("")
  );
}

for (const [line, at, alices, bobs] of [
  ["Hello world", 5, " big", " old"],
  ["Hello world", 5, "big ", "old "],
  ["Hello world", 6, "big ", "old "],
  ["Hello world", 11, " big", " old"],
  ["Hello world", 5, ", big", ", old"],
  ["Hello, world", 5, ", big", ", old"],
  ["Hello. World", 5, ". Big", ". Old"],
  ["Alpha", 0, "Ann ", "Abe "],
  ["Alpha", 0, "Bob ", "Cat "],
  ["Hello world", 5, " big", "XY"],
] as const) {
  test(`two who type "${alices}" and "${bobs}" at once at ${at} in "${line}" write whole words under their own names`, async () => {
    const rounds = KEYS_BETWEEN.flatMap((every) => [
      { every, swapped: false },
      { every, swapped: true },
    ]);
    const size = line.length + 2;
    await withTwoEditors(
      `${rounds.map(() => line).join("\n\n")}\n`,
      ({ alice, bob, server, sync }) => {
        for (const [index, { every, swapped }] of rounds.entries()) {
          const [first, second] = swapped ? [bob, alice] : [alice, bob];
          const lineStart = index * size + index * (alices.length + bobs.length);
          for (const view of [first, second]) placeCaret(view, lineStart + 1 + at);
          for (let key = 0; key < Math.max(alices.length, bobs.length); key += 1) {
            if (key < alices.length) typeText(first, alices.charAt(key));
            if (key < bobs.length) typeText(second, bobs.charAt(key));
            if ((key + 1) % every === 0) sync();
          }
          sync();
        }
        const whole = [`${alices}${bobs}`, `${bobs}${alices}`].map(
          (words) => `${line.slice(0, at)}${words}${line.slice(at)}`
        );
        const stored = server.getXmlFragment("prosemirror").toArray().map(lineText);
        expect(stored.filter((text) => !whole.includes(text))).toEqual([]);
        expect(stored).toHaveLength(rounds.length);
        for (const view of [alice, bob]) {
          expect(view.state.doc.children.map(({ textContent }) => textContent)).toEqual(stored);
          expect(lettersBy(view, "alice")).toEqual(
            rounds.map(({ swapped }) => (swapped ? bobs : alices))
          );
          expect(lettersBy(view, "bob")).toEqual(
            rounds.map(({ swapped }) => (swapped ? alices : bobs))
          );
        }
      },
      SHARED_UNDO
    );
  });
}

test("what somebody else types between two equal letters stays between them when the first is deleted at that moment", async () => {
  await withTwoEditors("book\n", ({ alice, bob, server, sync }) => {
    caretAt(alice, 2);
    caretAt(bob, 2);
    deleteTheLetterBefore(alice);
    typeText(bob, "X");
    sync();
    const letters = lettersOf(server.getXmlFragment("prosemirror"));
    expect(letters.map(({ letter }) => letter).join("")).toBe("bXok");
    for (const { state } of [alice, bob]) expect(state.doc.textContent).toBe("bXok");
  });
});

for (const [name, markdown, line] of [
  ["in front of a line that begins in bold", "**Alpha** beta\n", ["", "Alpha beta"]],
  ["behind inline code", "Alpha `beta` gamma\n", ["Alpha beta", " gamma"]],
] as const) {
  test(`two who type at once ${name} write whole words under their own names`, async () => {
    await withTwoEditors(
      `${markdown}\n${markdown}`,
      ({ alice, bob, server, sync }) => {
        const [before, after] = line;
        const size = before.length + after.length + 2;
        for (const [index, [first, second]] of [
          [alice, bob],
          [bob, alice],
        ].entries()) {
          const caret = index * (size + "cbdb".length) + 1 + before.length;
          for (const view of [first, second]) placeCaret(view, caret);
          for (const letter of "cbd") typeText(first, letter);
          typeText(second, "b");
          sync();
        }
        const whole = ["cbdb", "bcbd"].map((words) => `${before}${words}${after}`);
        const stored = server.getXmlFragment("prosemirror").toArray().map(lineText);
        expect(stored.filter((text) => !whole.includes(text))).toEqual([]);
        for (const view of [alice, bob]) {
          expect(view.state.doc.children.map(({ textContent }) => textContent)).toEqual(stored);
          expect(lettersBy(view, "alice")).toEqual(["cbd", "b"]);
          expect(lettersBy(view, "bob")).toEqual(["b", "cbd"]);
        }
      },
      SHARED_UNDO
    );
  });
}

test("a paste of several marks stays whole when somebody types at its place at that moment", async () => {
  await withTwoEditors("a**b**c\n\na**b**c\n", ({ alice, bob, server, sync }) => {
    for (const [index, [first, second]] of [
      [alice, bob],
      [bob, alice],
    ].entries()) {
      const { schema } = first.state;
      const { strong } = schema.marks;
      if (strong === undefined) throw new Error("the schema holds no bold");
      const words = [schema.text("x"), schema.text("y", [strong.create()]), schema.text("w")];
      const caret = index * (5 + 4) + 2;
      for (const view of [first, second]) placeCaret(view, caret);
      first.dispatch(first.state.tr.replace(caret, caret, new Slice(Fragment.from(words), 0, 0)));
      typeText(second, "z");
      sync();
    }
    for (const text of server.getXmlFragment("prosemirror").toArray().map(lineText)) {
      expect(["axywzbc", "azxywbc"]).toContain(text);
    }
  });
});

test("an old letter keeps its writer when somebody takes back the letter typed beside it while another types there", async () => {
  await withTwoEditors(
    "Alpha\n\nAlpha\n",
    ({ alice, bob, sync }) => {
      for (const [index, [first, second]] of [
        [alice, bob],
        [bob, alice],
      ].entries()) {
        for (const view of [first, second]) placeCaret(view, index * 8 + 3);
        typeText(first, "x");
        sync();
        deleteTheLetterBefore(first);
        typeText(second, "y");
        sync();
      }
      for (const view of [alice, bob]) {
        expect(view.state.doc.children.map(({ textContent }) => textContent)).toEqual([
          "Alypha",
          "Alypha",
        ]);
        expect(lettersBy(view, "alice")).toEqual(["", "y"]);
        expect(lettersBy(view, "bob")).toEqual(["y", ""]);
      }
    },
    SHARED_UNDO
  );
});
