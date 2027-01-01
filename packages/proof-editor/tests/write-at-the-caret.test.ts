import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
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

function lettersOf(fragment: Y.XmlFragment): Letter[] {
  const line = fragment.get(0);
  const text = line instanceof Y.XmlElement ? line.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) throw new Error("the first line holds no text");
  const letters: Letter[] = [];
  for (let item = text._start; item !== null; item = item.right) {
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

/** What act does to the first line: the letters that went in braces, the new ones in brackets. */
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

function erase(view: EditorView, towards: "back" | "forward"): void {
  const { from, to } = view.state.selection;
  const [start, end] = towards === "back" ? [from - 1, to] : [from, to + 1];
  view.dispatch(view.state.tr.delete(start, end));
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
  ...(["back", "forward"] as const).flatMap((towards) =>
    [
      { first: true, now: "bok", was: "b{o}ok" },
      { first: false, now: "bok", was: "bo{o}k" },
    ].map(({ first, now, was }) => ({
      act: (view: EditorView) => erase(view, towards),
      before: (view: EditorView) => caretAt(view, (first ? 1 : 2) + (towards === "back" ? 1 : 0)),
      line: "book",
      name: `${towards === "back" ? "Backspace behind" : "Delete in front of"} the ${first ? "first" : "second"} of two equal letters`,
      now,
      was,
    }))
  ),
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
      erase(view, "back");
    },
    line: "book",
    name: `a ${undo} Undo of a Backspace behind the first of two equal letters`,
    now: "b[o]ok",
    undo,
    was: "bok",
  })),
  {
    act: (view) => {
      const { strong } = view.state.schema.marks;
      if (strong === undefined) throw new Error("the schema holds no bold");
      view.dispatch(view.state.tr.addMark(2, 3, strong.create()));
    },
    before: (view) => select(view, 1, 2),
    line: "book",
    name: "bold on the first of two equal letters",
    now: "book",
    was: "book",
  },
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

/** In each line of view's document, the letters that carry name as the one who wrote them. */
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
  ["Hello world", 5, "XY", " big"],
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
        const stored = server
          .getXmlFragment("prosemirror")
          .toArray()
          .map((each) => ((each as Y.XmlElement).get(0) as Y.XmlText).toDelta())
          .map((delta: { insert: string }[]) => delta.map(({ insert }) => insert).join(""));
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

for (const towards of ["back", "forward"] as const) {
  test(`what somebody else types between two equal letters stays between them when the first is deleted ${towards === "back" ? "with Backspace" : "with Delete"} at that moment`, async () => {
    await withTwoEditors("book\n", ({ alice, bob, server, sync }) => {
      caretAt(alice, towards === "back" ? 2 : 1);
      caretAt(bob, 2);
      erase(alice, towards);
      typeText(bob, "X");
      sync();
      const letters = lettersOf(server.getXmlFragment("prosemirror"));
      expect(letters.map(({ letter }) => letter).join("")).toBe("bXok");
      for (const { state } of [alice, bob]) expect(state.doc.textContent).toBe("bXok");
    });
  });
}
